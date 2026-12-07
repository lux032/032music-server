package telegram

import (
	"os"
	"testing"

	"github.com/lux032/032music-server/internal/storage"
)

func TestMain(m *testing.M) {
	cleanup := storage.EnableMigrationTemplate()
	code := m.Run()
	cleanup()
	os.Exit(code)
}
