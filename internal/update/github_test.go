package update

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

func TestClient_FetchLatestReleaseAndETag(t *testing.T) {
	var gotAuth, gotIfNoneMatch string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/tortoise10h/buddy/releases/latest" {
			http.NotFound(w, r)
			return
		}
		gotAuth = r.Header.Get("Authorization")
		gotIfNoneMatch = r.Header.Get("If-None-Match")
		if gotIfNoneMatch == `W/"tag-v0.7.0"` {
			w.Header().Set("ETag", `W/"tag-v0.7.0"`)
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", `W/"tag-v0.7.0"`)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"tag_name":"v0.7.0","html_url":"https://github.com/tortoise10h/buddy/releases/tag/v0.7.0","assets":[{"name":"buddy-ctl-darwin-arm64","browser_download_url":"https://example.com/bin"}]}`)
	}))
	defer srv.Close()

	client := &Client{
		APIBase:    srv.URL,
		Repo:       DefaultRepo,
		UserAgent:  "buddy-ctl/v0.6.2",
		Token:      "secret-token",
		HTTPClient: srv.Client(),
	}

	rel, etag, err := client.FetchLatestRelease(context.Background(), "")
	if err != nil {
		t.Fatalf("FetchLatestRelease failed: %v", err)
	}
	if gotAuth != "Bearer secret-token" {
		t.Fatalf("Authorization = %q, want Bearer secret-token", gotAuth)
	}
	if rel.TagName != "v0.7.0" || etag != `W/"tag-v0.7.0"` {
		t.Fatalf("unexpected release=%+v etag=%q", rel, etag)
	}

	// Second request with ETag gets 304 Not Modified.
	_, etag2, err := client.FetchLatestRelease(context.Background(), etag)
	if !errors.Is(err, ErrNotModified) {
		t.Fatalf("expected ErrNotModified, got %v", err)
	}
	if gotIfNoneMatch != `W/"tag-v0.7.0"` || etag2 != `W/"tag-v0.7.0"` {
		t.Fatalf("unexpected ETag handling: header=%q returned=%q", gotIfNoneMatch, etag2)
	}
}

func TestClient_FetchReleaseByTagAndErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/tortoise10h/buddy/releases/tags/v0.6.1":
			fmt.Fprint(w, `{"tag_name":"v0.6.1","html_url":"https://example.com/v0.6.1"}`)
		case "/repos/tortoise10h/buddy/releases/tags/v9.9.9":
			w.WriteHeader(http.StatusNotFound)
		case "/repos/tortoise10h/buddy/releases/latest":
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.WriteHeader(http.StatusForbidden)
		default:
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	defer srv.Close()

	client := &Client{APIBase: srv.URL, Repo: DefaultRepo, HTTPClient: srv.Client()}

	rel, err := client.FetchReleaseByTag(context.Background(), "0.6.1")
	if err != nil || rel.TagName != "v0.6.1" {
		t.Fatalf("FetchReleaseByTag(0.6.1) = (%+v, %v)", rel, err)
	}

	if _, err := client.FetchReleaseByTag(context.Background(), "v9.9.9"); !errors.Is(err, ErrReleaseNotFound) {
		t.Fatalf("expected ErrReleaseNotFound, got %v", err)
	}

	if _, _, err := client.FetchLatestRelease(context.Background(), ""); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("expected ErrRateLimited, got %v", err)
	}
}

func TestClient_Timeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(200 * time.Millisecond)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	client := &Client{
		APIBase:    srv.URL,
		Repo:       DefaultRepo,
		HTTPClient: &http.Client{Timeout: 30 * time.Millisecond},
	}
	if _, _, err := client.FetchLatestRelease(context.Background(), ""); err == nil {
		t.Fatalf("expected timeout error")
	}
}

func TestParseChecksumsAndDownload(t *testing.T) {
	payload := []byte("hello-buddy-binary-content")
	sumBytes := sha256.Sum256(payload)
	wantSum := hex.EncodeToString(sumBytes[:])

	checksumsText := fmt.Sprintf("# comment\n%s  buddy-ctl-darwin-arm64\n%s *./buddy\n", strings.ToUpper(wantSum), wantSum)
	sums, err := ParseChecksums(strings.NewReader(checksumsText))
	if err != nil {
		t.Fatalf("ParseChecksums failed: %v", err)
	}
	if sums["buddy-ctl-darwin-arm64"] != wantSum || sums["buddy"] != wantSum {
		t.Fatalf("unexpected checksums map: %+v", sums)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(payload)
	}))
	defer srv.Close()

	f, err := os.CreateTemp(t.TempDir(), "dl-*")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	client := &Client{DownloadClient: srv.Client()}
	gotSum, n, err := client.DownloadToFile(context.Background(), srv.URL, f, 1024)
	if err != nil {
		t.Fatalf("DownloadToFile failed: %v", err)
	}
	if gotSum != wantSum || n != int64(len(payload)) {
		t.Fatalf("got sum=%s n=%d, want sum=%s n=%d", gotSum, n, wantSum, len(payload))
	}
}

func TestExpectedAssetName(t *testing.T) {
	got, err := ExpectedAssetName("darwin", "arm64")
	if err != nil || got != "buddy-ctl-darwin-arm64" {
		t.Fatalf("got (%q, %v)", got, err)
	}
	if _, err := ExpectedAssetName("windows", "amd64"); err == nil {
		t.Fatalf("expected unsupported OS error")
	}
	if _, err := ExpectedAssetName("linux", "386"); err == nil {
		t.Fatalf("expected unsupported arch error")
	}
}
