// Isolated E2E fixture for Daily Music Discovery: fake ListenBrainz, MusicButler RSS, iTunes JP, and covers.
import http from 'node:http';

const PORT = Number(process.env.DAILY_FAKE_PORT || 45448);
const TINY_PNG = Buffer.from([
  0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a,
  0x00, 0x00, 0x00, 0x0d, 0x49, 0x48, 0x44, 0x52,
  0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
  0x08, 0x02, 0x00, 0x00, 0x00, 0x90, 0x77, 0x53,
  0xde, 0x00, 0x00, 0x00, 0x0c, 0x49, 0x44, 0x41,
  0x54, 0x08, 0xd7, 0x63, 0xf8, 0xcf, 0xc0, 0x00,
  0x00, 0x03, 0x01, 0x01, 0x00, 0x18, 0xdd, 0x8d,
  0xb0, 0x00, 0x00, 0x00, 0x00, 0x49, 0x45, 0x4e,
  0x44, 0xae, 0x42, 0x60, 0x82
]);

const BASE = `http://127.0.0.1:${PORT}`;
const today = new Date();
const isoDate = (offsetDays) => {
  const d = new Date(today.getTime() + offsetDays * 86400 * 1000);
  return d.toISOString().slice(0, 10);
};
const recentDate = isoDate(-3);
const backlogDate = isoDate(-30);
const exploreDate = isoDate(-15);
const futureDate = isoDate(60);

http.createServer((req, res) => {
  const url = new URL(req.url, BASE);
  const send = (body, type = 'application/json', status = 200) => {
    res.writeHead(status, { 'Content-Type': type });
    res.end(body);
  };
  if (url.pathname === '/health') return send(String(process.pid), 'text/plain');
  if (url.pathname.startsWith('/cover/')) return send(TINY_PNG, 'image/png');

  if (url.pathname.startsWith('/users/feeds/')) {
    const rss = `<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0"><channel><title>E2E MusicButler</title>
  <item>
    <guid>e2e-mb-1</guid>
    <title>星街すいせい - E2E 新星单曲 (Single)</title>
    <pubDate>${new Date(today.getTime() - 86400 * 1000).toUTCString()}</pubDate>
    <description><![CDATA[
      <p>Release date: ${recentDate}</p>
      <img src="${BASE}/cover/suisei.png"/>
      <a href="https://music.apple.com/jp/album/10001">Apple Music</a>
      <a href="https://open.spotify.com/album/10001">Spotify</a>
    ]]></description>
  </item>
  <item>
    <guid>e2e-mb-future</guid>
    <title>夢限大みゅーたいぷ - E2E Future Album (Album)</title>
    <pubDate>${new Date(today.getTime() + 60 * 86400 * 1000).toUTCString()}</pubDate>
    <description><![CDATA[<p>Release date: ${futureDate}</p>]]></description>
  </item>
</channel></rss>`;
    return send(rss, 'application/rss+xml');
  }

  if (url.pathname.startsWith('/1/stats/user/') && url.pathname.endsWith('/artists')) {
    const range = url.searchParams.get('range');
    if (range === 'all_time') {
      const artists = [
        { artist_name: '星街すいせい', artist_mbids: ['11111111-1111-4111-8111-111111111111'], listen_count: 2500 },
        { artist_name: 'Reol', listen_count: 1300 }
      ];
      for (let i = 0; i < 28; i++) {
        artists.push({ artist_name: `TopArtist${String(i).padStart(2, '0')}`, listen_count: 500 - i });
      }
      artists.push({ artist_name: 'BacklogSinger', listen_count: 34 });
      return send(JSON.stringify({ payload: { artists, total_artist_count: artists.length } }));
    }
    return send(JSON.stringify({ payload: { artists: [], total_artist_count: 0 } }));
  }

  if (url.pathname.startsWith('/1/user/') && url.pathname.endsWith('/listens')) {
    return send(JSON.stringify({ payload: { listens: [] } }));
  }

  if (url.pathname === '/similar-artists/json') {
    return send(JSON.stringify([
      { artist_mbid: '22222222-2222-4222-8222-222222222222', name: 'ExploreIndieBand', score: 91 }
    ]));
  }

  if (url.pathname === '/search') {
    const term = url.searchParams.get('term');
    const entity = url.searchParams.get('entity');
    if (entity === 'musicArtist') {
      if (term === 'BacklogSinger') {
        return send(JSON.stringify({ resultCount: 1, results: [{ wrapperType: 'artist', artistId: 501, artistName: 'BacklogSinger' }] }));
      }
      if (term === 'ExploreIndieBand') {
        return send(JSON.stringify({ resultCount: 1, results: [{ wrapperType: 'artist', artistId: 601, artistName: 'ExploreIndieBand' }] }));
      }
    }
    return send(JSON.stringify({ resultCount: 0, results: [] }));
  }

  if (url.pathname === '/lookup') {
    const id = url.searchParams.get('id');
    const entity = url.searchParams.get('entity');
    if (id === '501' && entity === 'album') {
      return send(JSON.stringify({
        resultCount: 1,
        results: [{
          wrapperType: 'collection', collectionId: 5001, artistId: 501, artistName: 'BacklogSinger',
          collectionName: 'E2E Backlog Missed - Single', releaseDate: `${backlogDate}T00:00:00Z`,
          trackCount: 1, artworkUrl100: `${BASE}/cover/backlog.png`, collectionViewUrl: 'https://music.apple.com/jp/album/5001'
        }]
      }));
    }
    if (id === '601' && entity === 'album') {
      return send(JSON.stringify({
        resultCount: 1,
        results: [{
          wrapperType: 'collection', collectionId: 6001, artistId: 601, artistName: 'ExploreIndieBand',
          collectionName: 'E2E Explore Debut', releaseDate: `${exploreDate}T00:00:00Z`,
          trackCount: 8, artworkUrl100: `${BASE}/cover/explore.png`, collectionViewUrl: 'https://music.apple.com/jp/album/6001'
        }]
      }));
    }
    if (id === '6001' && entity === 'song') {
      return send(JSON.stringify({
        resultCount: 2,
        results: [
          { wrapperType: 'track', kind: 'song', collectionId: 6001, trackName: 'Opening Echo' },
          { wrapperType: 'track', kind: 'song', collectionId: 6001, trackName: 'Midnight Verse' }
        ]
      }));
    }
    return send(JSON.stringify({ resultCount: 0, results: [] }));
  }

  send('not found', 'text/plain', 404);
}).listen(PORT, '127.0.0.1');
