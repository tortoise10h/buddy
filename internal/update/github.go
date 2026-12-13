package update

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

const (
	DefaultRepo        = "tortoise10h/buddy"
	DefaultAPIBase     = "https://api.github.com"
	MaxBinaryBytes     = 100 << 20 // 100 MiB
	MaxChecksumsBytes  = 1 << 20   // 1 MiB
	ChecksumsAssetName = "checksums.txt"
)

var (
	ErrNotModified     = errors.New("release not modified")
	ErrReleaseNotFound = errors.New("release not found")
	ErrRateLimited     = errors.New("GitHub API rate limit exceeded")
)

// Asset represents a downloadable GitHub Release asset.
type Asset struct {
	Name               string `json:"name"`
	BrowserDownloadURL string `json:"browser_download_url"`
	Size               int64  `json:"size"`
}

// Release represents a GitHub Release response.
type Release struct {
	TagName    string  `json:"tag_name"`
	HTMLURL    string  `json:"html_url"`
	Draft      bool    `json:"draft"`
	Prerelease bool    `json:"prerelease"`
	Assets     []Asset `json:"assets"`
}

// FindAsset looks up an asset by exact filename.
func (r *Release) FindAsset(name string) (*Asset, bool) {
	if r == nil {
		return nil, false
	}
	for i := range r.Assets {
		if r.Assets[i].Name == name {
			return &r.Assets[i], true
		}
	}
	return nil, false
}

// ExpectedAssetName returns the expected buddy-ctl release binary asset name for GOOS/GOARCH.
func ExpectedAssetName(goos, goarch string) (string, error) {
	switch goos {
	case "darwin", "linux":
	default:
		return "", fmt.Errorf("unsupported operating system %q (supported: darwin, linux)", goos)
	}
	switch goarch {
	case "amd64", "arm64":
	default:
		return "", fmt.Errorf("unsupported architecture %q (supported: amd64, arm64)", goarch)
	}
	return fmt.Sprintf("buddy-ctl-%s-%s", goos, goarch), nil
}

// Client talks to GitHub Releases API and downloads release assets.
type Client struct {
	APIBase        string
	Repo           string
	UserAgent      string
	Token          string
	HTTPClient     *http.Client
	DownloadClient *http.Client
}

// NewClient constructs a GitHub Releases client using environment overrides when set.
func NewClient(version string, getenv func(string) string) *Client {
	if getenv == nil {
		getenv = os.Getenv
	}
	apiBase := strings.TrimSpace(getenv("BUDDY_UPDATE_API_BASE"))
	if apiBase == "" {
		apiBase = DefaultAPIBase
	}
	token := strings.TrimSpace(getenv("GITHUB_TOKEN"))
	if token == "" {
		token = strings.TrimSpace(getenv("GH_TOKEN"))
	}
	ua := "buddy-ctl"
	if strings.TrimSpace(version) != "" {
		ua = "buddy-ctl/" + strings.TrimSpace(version)
	}
	return &Client{
		APIBase:        strings.TrimRight(apiBase, "/"),
		Repo:           DefaultRepo,
		UserAgent:      ua,
		Token:          token,
		HTTPClient:     &http.Client{Timeout: 10 * time.Second},
		DownloadClient: &http.Client{Timeout: 2 * time.Minute},
	}
}

func (c *Client) apiClient() *http.Client {
	if c != nil && c.HTTPClient != nil {
		return c.HTTPClient
	}
	return &http.Client{Timeout: 10 * time.Second}
}

func (c *Client) dlClient() *http.Client {
	if c != nil && c.DownloadClient != nil {
		return c.DownloadClient
	}
	if c != nil && c.HTTPClient != nil {
		return c.HTTPClient
	}
	return &http.Client{Timeout: 2 * time.Minute}
}

func (c *Client) baseURL() string {
	if c != nil && strings.TrimSpace(c.APIBase) != "" {
		return strings.TrimRight(strings.TrimSpace(c.APIBase), "/")
	}
	return DefaultAPIBase
}

func (c *Client) repoName() string {
	if c != nil && strings.TrimSpace(c.Repo) != "" {
		return strings.TrimSpace(c.Repo)
	}
	return DefaultRepo
}

func (c *Client) setAPIHeaders(req *http.Request, etag string) {
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	ua := "buddy-ctl"
	if c != nil && c.UserAgent != "" {
		ua = c.UserAgent
	}
	req.Header.Set("User-Agent", ua)
	if c != nil && c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	if strings.TrimSpace(etag) != "" {
		req.Header.Set("If-None-Match", strings.TrimSpace(etag))
	}
}

// FetchLatestRelease queries /repos/<repo>/releases/latest with optional ETag support.
func (c *Client) FetchLatestRelease(ctx context.Context, etag string) (*Release, string, error) {
	endpoint := fmt.Sprintf("%s/repos/%s/releases/latest", c.baseURL(), c.repoName())
	return c.fetchRelease(ctx, endpoint, etag)
}

// FetchReleaseByTag queries /repos/<repo>/releases/tags/<tag>.
func (c *Client) FetchReleaseByTag(ctx context.Context, tag string) (*Release, error) {
	normalized := NormalizeTag(tag)
	if normalized == "" {
		return nil, fmt.Errorf("release tag is required")
	}
	endpoint := fmt.Sprintf("%s/repos/%s/releases/tags/%s", c.baseURL(), c.repoName(), url.PathEscape(normalized))
	rel, _, err := c.fetchRelease(ctx, endpoint, "")
	return rel, err
}

func (c *Client) fetchRelease(ctx context.Context, endpoint, etag string) (*Release, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, "", err
	}
	c.setAPIHeaders(req, etag)

	resp, err := c.apiClient().Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()

	respETag := strings.TrimSpace(resp.Header.Get("ETag"))

	switch resp.StatusCode {
	case http.StatusOK:
		var rel Release
		if err := json.NewDecoder(io.LimitReader(resp.Body, MaxChecksumsBytes)).Decode(&rel); err != nil {
			return nil, "", fmt.Errorf("failed to parse GitHub release JSON: %w", err)
		}
		if strings.TrimSpace(rel.TagName) == "" {
			return nil, "", fmt.Errorf("GitHub release response missing tag_name")
		}
		return &rel, respETag, nil
	case http.StatusNotModified:
		if respETag == "" {
			respETag = etag
		}
		return nil, respETag, ErrNotModified
	case http.StatusNotFound:
		return nil, "", ErrReleaseNotFound
	case http.StatusForbidden, http.StatusTooManyRequests:
		if resp.Header.Get("X-RateLimit-Remaining") == "0" || resp.StatusCode == http.StatusTooManyRequests {
			return nil, "", ErrRateLimited
		}
		return nil, "", fmt.Errorf("GitHub API returned HTTP %d", resp.StatusCode)
	default:
		return nil, "", fmt.Errorf("GitHub API returned HTTP %d", resp.StatusCode)
	}
}

// FetchChecksums downloads and parses a checksums.txt file into filename -> lowercase hex SHA256.
func (c *Client) FetchChecksums(ctx context.Context, downloadURL string) (map[string]string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, downloadURL, nil)
	if err != nil {
		return nil, err
	}
	ua := "buddy-ctl"
	if c != nil && c.UserAgent != "" {
		ua = c.UserAgent
	}
	req.Header.Set("User-Agent", ua)
	if c != nil && c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}

	resp, err := c.apiClient().Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("failed to download checksums: HTTP %d", resp.StatusCode)
	}
	return ParseChecksums(io.LimitReader(resp.Body, MaxChecksumsBytes))
}

// ParseChecksums parses sha256sum output ("<hex>  <filename>" or "<hex> *<filename>").
func ParseChecksums(r io.Reader) (map[string]string, error) {
	sums := make(map[string]string)
	scanner := bufio.NewScanner(r)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		sum := strings.ToLower(fields[0])
		if len(sum) != 64 {
			continue
		}
		if _, err := hex.DecodeString(sum); err != nil {
			continue
		}
		name := strings.TrimPrefix(fields[1], "*")
		name = strings.TrimPrefix(name, "./")
		sums[name] = sum
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	if len(sums) == 0 {
		return nil, fmt.Errorf("no valid SHA256 checksums found")
	}
	return sums, nil
}

// DownloadToFile streams downloadURL into dst (up to maxBytes) and returns its SHA256 hex digest.
func (c *Client) DownloadToFile(ctx context.Context, downloadURL string, dst *os.File, maxBytes int64) (string, int64, error) {
	if maxBytes <= 0 {
		maxBytes = MaxBinaryBytes
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, downloadURL, nil)
	if err != nil {
		return "", 0, err
	}
	ua := "buddy-ctl"
	if c != nil && c.UserAgent != "" {
		ua = c.UserAgent
	}
	req.Header.Set("User-Agent", ua)
	if c != nil && c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}

	resp, err := c.dlClient().Do(req)
	if err != nil {
		return "", 0, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", 0, fmt.Errorf("download failed: HTTP %d", resp.StatusCode)
	}

	hasher := sha256.New()
	limited := io.LimitReader(resp.Body, maxBytes+1)
	written, err := io.Copy(io.MultiWriter(dst, hasher), limited)
	if err != nil {
		return "", written, err
	}
	if written > maxBytes {
		return "", written, fmt.Errorf("download exceeded maximum allowed size (%d bytes)", maxBytes)
	}
	if written == 0 {
		return "", 0, fmt.Errorf("downloaded file is empty")
	}

	return hex.EncodeToString(hasher.Sum(nil)), written, nil
}
