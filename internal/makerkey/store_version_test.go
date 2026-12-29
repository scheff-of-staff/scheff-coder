package makerkey

import (
	"os"
	"path/filepath"
	"testing"
)

// A maker.json written by a later version of the service isn't guessed
// at: the keeper sets it aside and says why.
func TestLoad_ARecordOfAnotherVersionIsAnError(t *testing.T) {
	s, dir := openStore(t)
	if err := os.WriteFile(filepath.Join(dir, RecordFile), []byte(`{"version":2,"app_id":"7"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if rec, err := s.Load(); err == nil {
		t.Fatalf("version 2 loaded: %+v", rec)
	}
}
