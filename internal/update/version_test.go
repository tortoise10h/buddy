package update

import "testing"

func TestCompareSemver(t *testing.T) {
	tests := []struct {
		name string
		a, b string
		want int
	}{
		{"equal with v", "v0.6.2", "v0.6.2", 0},
		{"equal mixed v", "0.6.2", "v0.6.2", 0},
		{"patch newer", "v0.6.3", "v0.6.2", 1},
		{"minor newer multi-digit", "v0.10.0", "v0.9.9", 1},
		{"major newer", "v1.0.0", "v0.99.99", 1},
		{"older", "v0.4.1", "v0.5.0", -1},
		{"stable newer than prerelease", "v0.7.0", "v0.7.0-rc.1", 1},
		{"prerelease older than stable", "v0.7.0-rc.1", "v0.7.0", -1},
		{"prerelease numeric ordering", "v0.7.0-alpha.10", "v0.7.0-alpha.2", 1},
		{"prerelease numeric vs alpha", "v0.7.0-1", "v0.7.0-alpha", -1},
		{"prerelease length ordering", "v0.7.0-alpha.1", "v0.7.0-alpha", 1},
		{"build metadata ignored", "v0.7.0+abc", "v0.7.0+def", 0},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := CompareSemver(tc.a, tc.b)
			if err != nil {
				t.Fatalf("CompareSemver(%q, %q) error: %v", tc.a, tc.b, err)
			}
			if got != tc.want {
				t.Fatalf("CompareSemver(%q, %q) = %d, want %d", tc.a, tc.b, got, tc.want)
			}
		})
	}
}

func TestParseSemver_Invalid(t *testing.T) {
	invalid := []string{"", "v1.0", "v1.0.0.0", "abc", "v1.a.0", "v1.0.0-", "v1.0.0+", "v1.0.0-alpha..1"}
	for _, raw := range invalid {
		if _, err := ParseSemver(raw); err == nil {
			t.Errorf("ParseSemver(%q) expected error, got nil", raw)
		}
	}
}

func TestIsDevVersion(t *testing.T) {
	tests := []struct {
		v    string
		want bool
	}{
		{"", true},
		{"dev", true},
		{"v0.1.0-dev", true},
		{"0.1.0-dev", true},
		{"v0.6.2-dev.1", true},
		{"v0.6.2+dirty", true},
		{"v0.6.2", false},
		{"0.6.2", false},
		{"v0.7.0-rc.1", false},
	}
	for _, tc := range tests {
		if got := IsDevVersion(tc.v); got != tc.want {
			t.Errorf("IsDevVersion(%q) = %v, want %v", tc.v, got, tc.want)
		}
	}
}

func TestNormalizeTag(t *testing.T) {
	if got := NormalizeTag("0.6.2"); got != "v0.6.2" {
		t.Fatalf("got %q, want v0.6.2", got)
	}
	if got := NormalizeTag(" v0.6.2 "); got != "v0.6.2" {
		t.Fatalf("got %q, want v0.6.2", got)
	}
	if got := NormalizeTag("V1.2.3"); got != "v1.2.3" {
		t.Fatalf("got %q, want v1.2.3", got)
	}
}
