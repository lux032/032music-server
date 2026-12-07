package telegram

import (
	"fmt"
	"strings"
	"unicode/utf16"
)

const (
	maxTelegramUTF16Units = 3950
	maxSummaryAlbumLines  = 8
	truncationSuffix      = "\n…（内容已截断）"
	ellipsisSuffix        = "…"
)

type AlbumDigest struct {
	AlbumID        int64
	Title          string
	Artist         string
	Year           int
	AddedTracks    int
	TotalTracks    int64
	NewAlbum       bool
	Formats        string
	MaxSampleRate  int
	MaxBitDepth    int
	MaxBitrateKbps int
}

// FormatAudioSpec builds a concise human-readable audio format summary such as
// "FLAC · 48kHz / 24bit" or "MP3 · 320kbps".
func FormatAudioSpec(formats string, sampleRate, bitDepth, bitrateKbps int) string {
	formats = strings.TrimSpace(formats)
	if formats != "" {
		parts := strings.Split(formats, ",")
		cleaned := make([]string, 0, len(parts))
		for _, p := range parts {
			if p = strings.TrimSpace(p); p != "" {
				cleaned = append(cleaned, p)
			}
		}
		formats = strings.Join(cleaned, "/")
	}

	var detail string
	switch {
	case sampleRate > 0 && bitDepth > 0:
		detail = fmt.Sprintf("%s / %dbit", formatSampleRate(sampleRate), bitDepth)
	case sampleRate > 0 && isLosslessFormats(formats):
		detail = formatSampleRate(sampleRate)
	case bitrateKbps > 0:
		detail = fmt.Sprintf("%dkbps", bitrateKbps)
	case sampleRate > 0:
		detail = formatSampleRate(sampleRate)
	}

	switch {
	case formats != "" && detail != "":
		return formats + " · " + detail
	case formats != "":
		return formats
	default:
		return detail
	}
}

func isLosslessFormats(formats string) bool {
	upper := strings.ToUpper(formats)
	for _, token := range []string{"FLAC", "ALAC", "WAV", "AIFF", "APE", "WV", "DSF", "DFF"} {
		if strings.Contains(upper, token) {
			return true
		}
	}
	return false
}

func formatSampleRate(hz int) string {
	if hz <= 0 {
		return ""
	}
	if hz%1000 == 0 {
		return fmt.Sprintf("%dkHz", hz/1000)
	}
	khz := float64(hz) / 1000.0
	return strings.TrimRight(strings.TrimRight(fmt.Sprintf("%.1f", khz), "0"), ".") + "kHz"
}

// FormatAlbumMessage formats a single-album pure-text Telegram message without
// cover artwork or external links, reserving budget for required year, track
// counts, and audio quality lines so long titles/artists never crowd them out.
func FormatAlbumMessage(d AlbumDigest) string {
	title := strings.TrimSpace(d.Title)
	if title == "" {
		title = "未命名专辑"
	}
	artist := strings.TrimSpace(d.Artist)
	if artist == "" {
		artist = "未知歌手"
	}
	header := "新专辑入库"
	if !d.NewAlbum {
		header = "专辑新增曲目"
	}

	var tail strings.Builder
	if d.Year > 0 {
		tail.WriteString(fmt.Sprintf("\n年份：%d", d.Year))
	}
	spec := FormatAudioSpec(d.Formats, d.MaxSampleRate, d.MaxBitDepth, d.MaxBitrateKbps)
	tail.WriteString("\n曲目：")
	if d.NewAlbum {
		count := d.TotalTracks
		if count <= 0 {
			count = int64(d.AddedTracks)
		}
		tail.WriteString(fmt.Sprintf("%d 首", count))
	} else {
		total := d.TotalTracks
		if total < int64(d.AddedTracks) {
			total = int64(d.AddedTracks)
		}
		tail.WriteString(fmt.Sprintf("新增 %d 首 / 共 %d 首", d.AddedTracks, total))
	}
	if spec != "" {
		tail.WriteString("（")
		tail.WriteString(spec)
		tail.WriteString("）")
	}

	fixedText := header + "\n专辑：\n歌手：" + tail.String()
	budget := maxTelegramUTF16Units - utf16Len(fixedText)
	if budget < 20 {
		budget = 20
	}
	titleUnits := utf16Len(title)
	artistUnits := utf16Len(artist)
	if titleUnits+artistUnits > budget {
		half := budget / 2
		titleCap := half
		artistCap := budget - half
		if titleUnits < titleCap {
			artistCap = budget - titleUnits
		} else if artistUnits < artistCap {
			titleCap = budget - artistUnits
		}
		title = truncateFieldUTF16(title, titleCap)
		artist = truncateFieldUTF16(artist, artistCap)
	}

	var b strings.Builder
	b.WriteString(header)
	b.WriteString("\n专辑：")
	b.WriteString(title)
	b.WriteString("\n歌手：")
	b.WriteString(artist)
	b.WriteString(tail.String())
	return truncateTelegramText(b.String(), maxTelegramUTF16Units)
}

// FormatBatchSummaryMessage collapses a multi-album ingest batch into one
// concise pure-text summary message to prevent chat flooding.
func FormatBatchSummaryMessage(albums []AlbumDigest) string {
	var totalAdded int
	for _, a := range albums {
		totalAdded += a.AddedTracks
	}
	header := fmt.Sprintf("新音乐入库汇总（共 %d 张专辑，新增 %d 首曲目）", len(albums), totalAdded)
	limit := len(albums)
	if limit > maxSummaryAlbumLines {
		limit = maxSummaryAlbumLines
	}
	footer := ""
	if len(albums) > limit {
		footer = fmt.Sprintf("\n……等共 %d 张专辑", len(albums))
	}

	perLineBudget := 360
	if limit > 0 {
		avail := maxTelegramUTF16Units - utf16Len(header) - utf16Len(footer)
		if avail > 0 && avail/limit < perLineBudget {
			perLineBudget = avail / limit
		}
	}
	if perLineBudget < 40 {
		perLineBudget = 40
	}

	var b strings.Builder
	b.WriteString(header)
	for i := 0; i < limit; i++ {
		a := albums[i]
		title := strings.TrimSpace(a.Title)
		if title == "" {
			title = "未命名专辑"
		}
		artist := strings.TrimSpace(a.Artist)
		if artist == "" {
			artist = "未知歌手"
		}
		suffix := fmt.Sprintf("（+%d 首）", a.AddedTracks)
		metaBudget := perLineBudget - utf16Len("\n•  - ") - utf16Len(suffix)
		if metaBudget < 16 {
			metaBudget = 16
		}
		if utf16Len(title)+utf16Len(artist) > metaBudget {
			half := metaBudget / 2
			titleCap := half
			artistCap := metaBudget - half
			if utf16Len(title) < titleCap {
				artistCap = metaBudget - utf16Len(title)
			} else if utf16Len(artist) < artistCap {
				titleCap = metaBudget - utf16Len(artist)
			}
			title = truncateFieldUTF16(title, titleCap)
			artist = truncateFieldUTF16(artist, artistCap)
		}
		b.WriteString(fmt.Sprintf("\n• %s - %s%s", title, artist, suffix))
	}
	b.WriteString(footer)
	return truncateTelegramText(b.String(), maxTelegramUTF16Units)
}

func truncateFieldUTF16(s string, maxUnits int) string {
	if utf16Len(s) <= maxUnits {
		return s
	}
	budget := maxUnits - utf16Len(ellipsisSuffix)
	if budget < 1 {
		budget = 1
	}
	var b strings.Builder
	units := 0
	for _, r := range s {
		rUnits := len(utf16.Encode([]rune{r}))
		if units+rUnits > budget {
			break
		}
		b.WriteRune(r)
		units += rUnits
	}
	return strings.TrimRight(b.String(), " \t\r\n") + ellipsisSuffix
}

func truncateTelegramText(s string, maxUnits int) string {
	if utf16Len(s) <= maxUnits {
		return s
	}
	budget := maxUnits - utf16Len(truncationSuffix)
	if budget < 1 {
		budget = 1
	}
	var b strings.Builder
	units := 0
	for _, r := range s {
		rUnits := len(utf16.Encode([]rune{r}))
		if units+rUnits > budget {
			break
		}
		b.WriteRune(r)
		units += rUnits
	}
	return strings.TrimRight(b.String(), "\n ") + truncationSuffix
}

func utf16Len(s string) int {
	n := 0
	for _, r := range s {
		if r > 0xFFFF {
			n += 2
		} else {
			n++
		}
	}
	return n
}
