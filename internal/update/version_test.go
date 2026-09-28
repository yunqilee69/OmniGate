package update

import "testing"

func TestParseSemver(t *testing.T) {
	tests := []struct {
		name   string
		in     string
		want   semver
		wantOK bool
	}{
		{"tag with v", "v0.7.2", semver{0, 7, 2, ""}, true},
		{"no v", "0.7.2", semver{0, 7, 2, ""}, true},
		{"prerelease", "v1.2.3-rc1", semver{1, 2, 3, "rc1"}, true},
		{"two parts pads zero", "v2.1", semver{2, 1, 0, ""}, true},
		{"one part pads zero", "v3", semver{3, 0, 0, ""}, true},
		{"uppercase V", "V1.0.0", semver{1, 0, 0, ""}, true},
		{"dev build", "dev", semver{}, false},
		{"empty", "", semver{}, false},
		{"snapshot style suffix", "0.7.3-next", semver{0, 7, 3, "next"}, true},
		{"empty prerelease", "1.0.0-", semver{}, false},
		{"four parts", "1.2.3.4", semver{}, false},
		{"non numeric", "v1.x.0", semver{}, false},
		{"negative", "v-1.0.0", semver{}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := parseSemver(tt.in)
			if ok != tt.wantOK {
				t.Fatalf("parseSemver(%q) ok = %v, want %v", tt.in, ok, tt.wantOK)
			}
			if !tt.wantOK {
				return
			}
			if got != tt.want {
				t.Errorf("parseSemver(%q) = %+v, want %+v", tt.in, got, tt.want)
			}
		})
	}
}

func TestIsNewer(t *testing.T) {
	tests := []struct {
		name    string
		current string
		latest  string
		want    bool
	}{
		{"patch bump", "0.7.2", "v0.7.3", true},
		{"minor bump", "0.7.2", "v0.8.0", true},
		{"major bump", "0.7.2", "v1.0.0", true},
		{"same with v prefix", "0.7.2", "v0.7.2", false},
		{"older release", "0.8.0", "v0.7.2", false},
		{"release beats prerelease", "1.0.0-rc1", "v1.0.0", true},
		{"same core prerelease is not an upgrade", "1.0.1", "v1.0.1-rc1", false},
		{"higher core prerelease is still newer", "1.0.0", "v1.0.1-rc1", true},
		{"two prereleases treated equal", "1.0.0-rc1", "v1.0.0-rc2", false},
		{"dev build never nags", "dev", "v9.9.9", false},
		{"unparsable latest", "0.7.2", "not-a-version", false},
		{"snapshot local", "0.7.3-next", "v0.8.0", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := IsNewer(tt.current, tt.latest); got != tt.want {
				t.Errorf("IsNewer(%q, %q) = %v, want %v", tt.current, tt.latest, got, tt.want)
			}
		})
	}
}

func TestAssetNames(t *testing.T) {
	tests := []struct {
		name       string
		tag        string
		goos       string
		goarch     string
		wantAsset  string
		wantSum    string
		wantBinary string
	}{
		{
			name: "linux amd64", tag: "v0.7.2", goos: "linux", goarch: "amd64",
			wantAsset:  "omnigate-0.7.2-linux-amd64.tar.gz",
			wantSum:    "omnigate_0.7.2_checksums.txt",
			wantBinary: "omnigate",
		},
		{
			name: "darwin arm64", tag: "v1.0.0-rc1", goos: "darwin", goarch: "arm64",
			wantAsset:  "omnigate-1.0.0-rc1-darwin-arm64.tar.gz",
			wantSum:    "omnigate_1.0.0-rc1_checksums.txt",
			wantBinary: "omnigate",
		},
		{
			name: "windows", tag: "v0.7.2", goos: "windows", goarch: "arm64",
			wantAsset:  "omnigate-0.7.2-windows-arm64.tar.gz",
			wantSum:    "omnigate_0.7.2_checksums.txt",
			wantBinary: "omnigate.exe",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := assetName(tt.tag, tt.goos, tt.goarch); got != tt.wantAsset {
				t.Errorf("assetName = %q, want %q", got, tt.wantAsset)
			}
			if got := checksumName(tt.tag); got != tt.wantSum {
				t.Errorf("checksumName = %q, want %q", got, tt.wantSum)
			}
			if got := binaryName(tt.goos); got != tt.wantBinary {
				t.Errorf("binaryName = %q, want %q", got, tt.wantBinary)
			}
		})
	}
}

func TestPlatformSupported(t *testing.T) {
	tests := []struct {
		goos, goarch string
		want         bool
	}{
		{"linux", "amd64", true},
		{"darwin", "arm64", true},
		{"windows", "amd64", true},
		{"linux", "386", false},
		{"freebsd", "amd64", false},
	}
	for _, tt := range tests {
		if got := platformSupported(tt.goos, tt.goarch); got != tt.want {
			t.Errorf("platformSupported(%s, %s) = %v, want %v", tt.goos, tt.goarch, got, tt.want)
		}
	}
}
