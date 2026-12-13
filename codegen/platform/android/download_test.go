package android

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
)

// Maven Central answers Go's default User-Agent with 429, so a download
// names itself, as the resolver does.
func TestDownloadFileNamesItself(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Get("User-Agent")
		w.Write([]byte("x"))
	}))
	defer srv.Close()
	if err := downloadFile(srv.URL, filepath.Join(t.TempDir(), "f")); err != nil {
		t.Fatal(err)
	}
	if got != "sngl" {
		t.Errorf("User-Agent = %q, want %q", got, "sngl")
	}
}
