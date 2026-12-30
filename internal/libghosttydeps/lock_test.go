package libghosttydeps

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestCommittedDependencyUnit(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}

	if err := Verify(root); err != nil {
		t.Fatal(err)
	}
}

func TestTreeSHA256BindsPathsAndContent(t *testing.T) {
	root := t.TempDir()
	write := func(name, content string) {
		t.Helper()

		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatal(err)
		}

		if err := os.WriteFile(path, []byte(content), 0o644); err != nil { //nolint:gosec // test fixture
			t.Fatal(err)
		}
	}
	write("bothy/braw.h", "canny")
	write("croft.h", "dreich")

	first, err := TreeSHA256(root)
	if err != nil {
		t.Fatal(err)
	}

	second, err := TreeSHA256(root)
	if err != nil {
		t.Fatal(err)
	}

	if first != second {
		t.Fatalf("stable tree digest = %q then %q", first, second)
	}

	write("croft.h", "thrawn")

	changed, err := TreeSHA256(root)
	if err != nil {
		t.Fatal(err)
	}

	if changed == first {
		t.Fatal("tree digest did not bind changed bytes")
	}
}

func TestReplaceNoticesInventoryRejectsMissingMarkers(t *testing.T) {
	lock := Lock{SchemaVersion: 1}

	_, err := ReplaceNoticesInventory("braw", lock)
	if err == nil || !strings.Contains(err.Error(), "markers") {
		t.Fatalf("missing-marker error = %v", err)
	}
}

func TestValidateShortGhosttyCommitDoesNotPanic(t *testing.T) {
	lock := Lock{SchemaVersion: 1}

	err := lock.Validate()
	if err == nil || !strings.Contains(err.Error(), "Ghostty commit") {
		t.Fatalf("short-commit validation error = %v", err)
	}
}

func TestDecodeLockRejectsTrailingJSON(t *testing.T) {
	_, err := decodeLock([]byte(`{} {}`), true)
	if err == nil || !strings.Contains(err.Error(), "trailing JSON") {
		t.Fatalf("trailing JSON error = %v", err)
	}
}

func TestGenerationDecodeAllowsStaleDerivedURLs(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(filepath.Join(root, LockFilename))
	if err != nil {
		t.Fatal(err)
	}

	lock, err := decodeLock(data, true)
	if err != nil {
		t.Fatal(err)
	}

	lock.Ghostty.Commit = strings.Repeat("a", 40)
	lock.SPDXTools.Version += "-next"

	stale, err := json.Marshal(lock)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := decodeLock(stale, true); err == nil ||
		!strings.Contains(err.Error(), "Apple artifact URL") ||
		!strings.Contains(err.Error(), "SPDX tools URL") {
		t.Fatalf("strict stale-projection error = %v", err)
	}

	if _, err := decodeLock(stale, false); err != nil {
		t.Fatalf("generation decode rejected stale derived URLs: %v", err)
	}
}

func TestStrictLockRejectsPendingArtifactPlaceholders(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}

	lock, err := LoadLock(filepath.Join(root, LockFilename))
	if err != nil {
		t.Fatal(err)
	}

	stageNativeArtifactPlaceholders(&lock)

	data, err := json.Marshal(lock)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := decodeLock(data, true); err == nil ||
		!strings.Contains(err.Error(), "Apple artifact SHA-256 is a placeholder") ||
		!strings.Contains(err.Error(), "Linux amd64 artifact SHA-256 is a placeholder") ||
		!strings.Contains(err.Error(), "Linux arm64 artifact SHA-256 is a placeholder") {
		t.Fatalf("strict placeholder error = %v", err)
	}

	if _, err := decodeLock(data, false); err != nil {
		t.Fatalf("artifact preparation decode rejected placeholders: %v", err)
	}
}

func TestRefreshLinuxArtifactsConsumesCommitBoundReleaseAssets(t *testing.T) {
	lock := artifactFixtureLock("2222222222222222222222222222222222222222")

	amd64Archive := []byte("braw amd64 archive")
	arm64Archive := []byte("braw arm64 archive")
	transport := roundTripFunc(func(request *http.Request) (*http.Response, error) {
		switch request.URL.String() {
		case "https://api.github.com/repos/d0ugal/graith/releases/tags/" + linuxArtifactTag(lock):
			body := fmt.Sprintf(`{
					"body": "Reviewed artifacts\nGhostty commit: %s\ngo-libghostty commit: %s\nZig version: %s\n",
					"assets": [
						{"name":"libghostty-vt-linux-amd64.tar.gz","digest":"sha256:%s","browser_download_url":"%s"},
						{"name":"libghostty-vt-linux-arm64.tar.gz","digest":"sha256:%s","browser_download_url":"%s"}
						]
					}`, lock.Ghostty.Commit, lock.GoLibghostty.Commit, lock.Zig.Version,
				bytesSHA256(amd64Archive), linuxArtifactURL(lock, "amd64"),
				bytesSHA256(arm64Archive), linuxArtifactURL(lock, "arm64"))

			return response(http.StatusOK, body), nil
		case linuxArtifactURL(lock, "amd64"):
			return response(http.StatusOK, string(amd64Archive)), nil
		case linuxArtifactURL(lock, "arm64"):
			return response(http.StatusOK, string(arm64Archive)), nil
		default:
			return response(http.StatusNotFound, "dreich"), nil
		}
	})
	withHTTPClient(t, &http.Client{Transport: transport})

	if err := refreshLinuxArtifacts(context.Background(), &lock); err != nil {
		t.Fatal(err)
	}

	if lock.Ghostty.LinuxArtifacts.AMD64.URL != linuxArtifactURL(lock, "amd64") ||
		lock.Ghostty.LinuxArtifacts.AMD64.SHA256 != bytesSHA256(amd64Archive) {
		t.Fatalf("amd64 artifact = %#v", lock.Ghostty.LinuxArtifacts.AMD64)
	}

	if lock.Ghostty.LinuxArtifacts.ARM64.URL != linuxArtifactURL(lock, "arm64") ||
		lock.Ghostty.LinuxArtifacts.ARM64.SHA256 != bytesSHA256(arm64Archive) {
		t.Fatalf("arm64 artifact = %#v", lock.Ghostty.LinuxArtifacts.ARM64)
	}
}

func TestRefreshLinuxArtifactsFailsActionablyWhenReleaseIsMissing(t *testing.T) {
	transport := roundTripFunc(func(request *http.Request) (*http.Response, error) {
		return response(http.StatusNotFound, "missing"), nil
	})
	withHTTPClient(t, &http.Client{Transport: transport})

	lock := artifactFixtureLock("3333333333333333333333333333333333333333")

	err := refreshLinuxArtifacts(context.Background(), &lock)
	if err == nil ||
		!strings.Contains(err.Error(), "download Linux amd64 artifact") ||
		!strings.Contains(err.Error(), "publish the reviewed Linux artifacts") ||
		!strings.Contains(err.Error(), linuxArtifactTag(lock)) {
		t.Fatalf("missing release error = %v", err)
	}
}

func TestNativeArtifactTagsIncludeToolchainAndWrapperInputs(t *testing.T) {
	lock := artifactFixtureLock("4444444444444444444444444444444444444444")

	if got, want := appleArtifactTag(lock), "libghostty-vt-4444444-go-1111111-zig-0.15.2"; got != want {
		t.Fatalf("Apple artifact tag = %s, want %s", got, want)
	}

	lock.Zig.Version = "0.16.0+dev/canny"
	if got, want := linuxArtifactTag(lock), "libghostty-vt-4444444-go-1111111-zig-0.16.0-dev-canny-linux"; got != want {
		t.Fatalf("Linux artifact tag = %s, want %s", got, want)
	}
}

func artifactFixtureLock(ghosttyCommit string) Lock {
	return Lock{
		GoLibghostty: GoDependency{Commit: "1111111111111111111111111111111111111111"},
		Ghostty:      Ghostty{Commit: ghosttyCommit},
		Zig:          Zig{Version: "0.15.2"},
	}
}

func TestFollowWrapperGhosttyPin(t *testing.T) {
	const (
		previous = "1111111111111111111111111111111111111111"
		approved = "2222222222222222222222222222222222222222"
		updated  = "3333333333333333333333333333333333333333"
	)

	lock := Lock{
		GoLibghostty: GoDependency{TestedGhosttyCommit: previous},
		Ghostty:      Ghostty{Commit: approved},
	}
	if followWrapperGhosttyPin(&lock, previous) {
		t.Fatal("unchanged wrapper pin reported an update")
	}

	if lock.Ghostty.Commit != approved {
		t.Fatalf("approved Ghostty commit = %s, want %s", lock.Ghostty.Commit, approved)
	}

	if !followWrapperGhosttyPin(&lock, updated) {
		t.Fatal("changed wrapper pin was not reported")
	}

	if lock.Ghostty.Commit != updated || lock.GoLibghostty.TestedGhosttyCommit != updated {
		t.Fatalf("wrapper pair = Ghostty %s, tested %s; want %s", lock.Ghostty.Commit, lock.GoLibghostty.TestedGhosttyCommit, updated)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (fn roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return fn(request)
}

func withHTTPClient(t *testing.T, client *http.Client) {
	t.Helper()

	previous := httpClient
	httpClient = client

	t.Cleanup(func() {
		httpClient = previous
	})
}

func response(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Status:     fmt.Sprintf("%d %s", status, http.StatusText(status)),
		Body:       io.NopCloser(strings.NewReader(body)),
		Header:     make(http.Header),
	}
}

func TestReconcileVersion(t *testing.T) {
	selected := "1.0.0"
	if err := reconcileVersion("uucode", "2.0.0", &selected, false); err == nil || !strings.Contains(err.Error(), "compatible Ghostty") {
		t.Fatalf("incompatible transitive error = %v", err)
	}

	if selected != "1.0.0" {
		t.Fatalf("rejected version changed to %s", selected)
	}

	if err := reconcileVersion("uucode", "2.0.0", &selected, true); err != nil {
		t.Fatal(err)
	}

	if selected != "2.0.0" {
		t.Fatalf("derived version = %s, want 2.0.0", selected)
	}
}

func TestRefreshZigReadsLicenseFromVerifiedSourceArchive(t *testing.T) {
	const (
		version   = "0.17.0"
		sourceURL = "https://ziglang.org/download/0.17.0/zig-0.17.0.tar.xz"
		linuxURL  = "https://ziglang.org/download/0.17.0/zig-x86_64-linux-0.17.0.tar.xz"
	)

	linux := []byte("braw linux archive")

	tests := map[string]struct {
		files   map[string]string
		digest  string
		wantErr string
	}{
		"license present": {
			files: map[string]string{"LICENSE": "canny license", "lib/LICENSE": "dreich nested license"},
		},
		"license missing": {
			files:   map[string]string{"README.md": "bothy"},
			wantErr: "read zig-0.17.0/LICENSE from the Zig source archive",
		},
		"license empty": {
			files:   map[string]string{"LICENSE": ""},
			wantErr: "is empty",
		},
		"archive digest mismatch": {
			files:   map[string]string{"LICENSE": "thrawn license"},
			digest:  strings.Repeat("a", 64),
			wantErr: "want index digest",
		},
	}

	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			source := zigSourceArchive(t, version, test.files)

			digest := test.digest
			if digest == "" {
				digest = bytesSHA256(source)
			}

			withHTTPClient(t, &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
				switch request.URL.String() {
				case "https://ziglang.org/download/index.json":
					return response(http.StatusOK, fmt.Sprintf(
						`{"%s":{"src":{"tarball":"%s","shasum":"%s"},"x86_64-linux":{"tarball":"%s","shasum":"%s"}}}`,
						version, sourceURL, digest, linuxURL, bytesSHA256(linux))), nil
				case sourceURL:
					return response(http.StatusOK, string(source)), nil
				case linuxURL:
					return response(http.StatusOK, string(linux)), nil
				default:
					return response(http.StatusGatewayTimeout, "dreich"), nil
				}
			})})

			lock := Lock{Zig: Zig{Repository: "https://codeberg.org/ziglang/zig", Version: version}}
			err := refreshZig(context.Background(), &lock)

			if test.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), test.wantErr) {
					t.Fatalf("refreshZig error = %v, want %q", err, test.wantErr)
				}

				return
			}

			if err != nil {
				t.Fatal(err)
			}

			if got, want := lock.Zig.LicenseSHA256, bytesSHA256([]byte(test.files["LICENSE"])); got != want {
				t.Fatalf("Zig license SHA-256 = %s, want %s", got, want)
			}
		})
	}
}

func zigSourceArchive(t *testing.T, version string, files map[string]string) []byte {
	t.Helper()

	root := t.TempDir()
	top := "zig-" + version

	for name, content := range files {
		file := filepath.Join(root, top, name)
		if err := os.MkdirAll(filepath.Dir(file), 0o750); err != nil {
			t.Fatal(err)
		}

		if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	archive := filepath.Join(t.TempDir(), "source.tar.xz")
	if output, err := exec.Command("tar", "-cJf", archive, "-C", root, top).CombinedOutput(); err != nil {
		t.Fatalf("create Zig source archive: %v\n%s", err, output)
	}

	data, err := os.ReadFile(archive)
	if err != nil {
		t.Fatal(err)
	}

	return data
}

func TestGoModuleDownloadRetriesTransientChecksumFailure(t *testing.T) {
	ctx := context.Background()
	attempts := 0

	runner := func(context.Context, string, string, ...string) ([]byte, error) {
		attempts++
		if attempts < 3 {
			return nil, errors.New("run go mod download: reading https://sum.golang.org/lookup/go.mitchellh.com/libghostty@v0.0.0-bairn: 500 Internal Server Error")
		}

		return []byte(`{"Version":"v0.0.0-bairn"}`), nil
	}

	output, err := runWithRetry(ctx, "", retryPolicy{attempts: 4}, isTransientGoModuleDownloadError, runner, "go", "mod", "download")
	if err != nil {
		t.Fatal(err)
	}

	if attempts != 3 {
		t.Fatalf("go mod download attempts = %d, want 3", attempts)
	}

	if string(output) != `{"Version":"v0.0.0-bairn"}` {
		t.Fatalf("go mod download output = %s", output)
	}
}

func TestGoModuleDownloadDoesNotRetryPermanentFailure(t *testing.T) {
	ctx := context.Background()
	attempts := 0

	runner := func(context.Context, string, string, ...string) ([]byte, error) {
		attempts++
		return nil, errors.New("run go mod download: unknown revision dreich")
	}

	if _, err := runWithRetry(ctx, "", retryPolicy{attempts: 4}, isTransientGoModuleDownloadError, runner, "go", "mod", "download"); err == nil {
		t.Fatal("permanent go mod download failure was accepted")
	}

	if attempts != 1 {
		t.Fatalf("go mod download attempts = %d, want 1", attempts)
	}
}

func TestPrimaryDependencyDiffers(t *testing.T) {
	previous := Lock{
		GoLibghostty: GoDependency{Commit: strings.Repeat("1", 40)},
		Ghostty:      Ghostty{Commit: strings.Repeat("2", 40)},
		Zig:          Zig{Version: "0.15.2"},
	}
	current := previous

	current.Zig.Version = "canny"
	if primaryDependencyDiffers(previous, current) {
		t.Fatal("transitive-only change reported as a primary update")
	}

	current.Ghostty.Commit = strings.Repeat("3", 40)
	if !primaryDependencyDiffers(previous, current) {
		t.Fatal("Ghostty change was not reported as a primary update")
	}
}

func TestArtifactDependencyDiffers(t *testing.T) {
	previous := Lock{
		GoLibghostty: GoDependency{Commit: strings.Repeat("1", 40)},
		Ghostty:      Ghostty{Commit: strings.Repeat("2", 40)},
		Zig:          Zig{Version: "0.15.2"},
	}
	current := previous

	if artifactDependencyDiffers(previous, current) {
		t.Fatal("unchanged artifact inputs reported an update")
	}

	current.Zig.Version = "0.16.0"
	if !artifactDependencyDiffers(previous, current) {
		t.Fatal("Zig change was not reported as an artifact update")
	}
}

func TestLicenseReviewBindsEvidenceAndConclusion(t *testing.T) {
	lock := Lock{
		GoLibghostty: GoDependency{LicenseSHA256: strings.Repeat("1", 64), LicenseConclusion: "MIT"},
		Ghostty:      Ghostty{LicenseSHA256: strings.Repeat("2", 64), LicenseConclusion: "MIT"},
		Zig:          Zig{LicenseSHA256: strings.Repeat("3", 64), LicenseConclusion: "MIT"},
		Uucode: Uucode{
			LicenseSHA256: strings.Repeat("4", 64), DecoderNoticeSHA256: strings.Repeat("5", 64),
			UnicodeNoticeSHA256: strings.Repeat("6", 64), LicenseConclusion: "MIT AND Unicode-3.0",
		},
		Highway: Highway{
			LicenseSHA256: strings.Repeat("7", 64), LicenseConclusion: "BSD-3-Clause", LicenseDeclared: "Apache-2.0 OR BSD-3-Clause",
		},
		Simdutf: Simdutf{
			LicenseSHA256: strings.Repeat("8", 64), LicenseConclusion: "MIT", LicenseDeclared: "Apache-2.0 OR MIT",
		},
	}
	AcceptLicenseReviews(&lock)

	if err := VerifyLicenseReviews(lock); err != nil {
		t.Fatal(err)
	}

	lock.Uucode.UnicodeNoticeSHA256 = strings.Repeat("9", 64)

	lock.Highway.LicenseConclusion = "Apache-2.0"
	if err := VerifyLicenseReviews(lock); err == nil || !strings.Contains(err.Error(), "uucode") || !strings.Contains(err.Error(), "Highway") {
		t.Fatalf("changed license review error = %v", err)
	}
}

func TestGeneratedUnitRollbackRestoresEveryManagedPath(t *testing.T) {
	root := t.TempDir()
	for _, name := range generatedUnitFiles {
		writeTestFile(t, filepath.Join(root, name), "old "+name)
	}

	writeTestFile(t, filepath.Join(root, generatedHeaders, "braw.h"), "canny")

	wantErr := errors.New("dreich late failure")

	err := withGeneratedUnitRollback(root, func() error {
		for _, name := range generatedUnitFiles {
			writeTestFile(t, filepath.Join(root, name), "changed "+name)
		}

		if removeErr := os.RemoveAll(filepath.Join(root, generatedHeaders)); removeErr != nil {
			t.Fatal(removeErr)
		}

		writeTestFile(t, filepath.Join(root, generatedHeaders, "thrawn.h"), "blether")

		return wantErr
	})
	if !errors.Is(err, wantErr) {
		t.Fatalf("rollback error = %v, want %v", err, wantErr)
	}

	for _, name := range generatedUnitFiles {
		data, readErr := os.ReadFile(filepath.Join(root, name))
		if readErr != nil {
			t.Fatal(readErr)
		}

		if string(data) != "old "+name {
			t.Fatalf("restored %s = %q", name, data)
		}
	}

	data, err := os.ReadFile(filepath.Join(root, generatedHeaders, "braw.h"))
	if err != nil || string(data) != "canny" {
		t.Fatalf("restored header = %q, %v", data, err)
	}

	if _, err := os.Stat(filepath.Join(root, generatedHeaders, "thrawn.h")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("new header survived rollback: %v", err)
	}
}

func TestVerifyRejectsEveryStaleProjection(t *testing.T) {
	sourceRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}

	lock, err := LoadLock(filepath.Join(sourceRoot, LockFilename))
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name      string
		path      string
		old       string
		replace   string
		wantError string
	}{
		{"notice", NoticesFilename, "wrapper-tested Ghostty commit", "stale wrapper-tested Ghostty commit", "notice inventory is stale"},
		{"SPDX", SPDXFilename, `"spdxVersion": "SPDX-2.3"`, `"spdxVersion": "SPDX-2.2"`, "generated SPDX inventory is stale"},
		{"go.mod", "go.mod", lock.GoLibghostty.Version, "v0.0.0-20000101000000-111111111111", "go-libghostty requirement does not match"},
		{"go.sum", "go.sum", lock.GoLibghostty.ModuleSum, "h1:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=", "module sum does not match"},
		{"header", filepath.Join(generatedHeaders, "vt.h"), "#define", "#define STALE 1\n#define", "header tree SHA-256"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			root := copyCommittedUnit(t, sourceRoot)
			path := filepath.Join(root, test.path)

			data, readErr := os.ReadFile(path)
			if readErr != nil {
				t.Fatal(readErr)
			}

			stale := strings.Replace(string(data), test.old, test.replace, 1)
			if stale == string(data) {
				t.Fatalf("stale fixture pattern %q not found in %s", test.old, test.path)
			}

			if writeErr := os.WriteFile(path, []byte(stale), 0o644); writeErr != nil { //nolint:gosec // test fixture
				t.Fatal(writeErr)
			}

			if verifyErr := Verify(root); verifyErr == nil || !strings.Contains(verifyErr.Error(), test.wantError) {
				t.Fatalf("stale %s verification error = %v", test.name, verifyErr)
			}
		})
	}
}

func TestGeneratedProjectionAllowsPendingLicenseReviewButMergeGateRejectsIt(t *testing.T) {
	sourceRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}

	root := copyCommittedUnit(t, sourceRoot)

	lockPath := filepath.Join(root, LockFilename)

	lock, err := LoadLock(lockPath)
	if err != nil {
		t.Fatal(err)
	}

	lock.Ghostty.LicenseSHA256 = strings.Repeat("a", 64)
	if err := WriteLock(lockPath, lock); err != nil {
		t.Fatal(err)
	}

	if err := writeGeneratedMetadata(root, lock); err != nil {
		t.Fatal(err)
	}

	if err := VerifyGenerated(root); err != nil {
		t.Fatalf("mechanical projection with pending review = %v", err)
	}

	if err := Verify(root); err == nil || !strings.Contains(err.Error(), "Ghostty license evidence or conclusion changed") {
		t.Fatalf("pending license review merge-gate error = %v", err)
	}
}

func copyCommittedUnit(t *testing.T, sourceRoot string) string {
	t.Helper()

	root := t.TempDir()

	files := []string{
		LockFilename,
		SPDXFilename,
		NoticesFilename,
		"go.mod",
		"go.sum",
		"scripts/libghostty-native.sh",
		"scripts/build-libghostty-apple.sh",
		".github/workflows/libghostty-native.yml",
	}
	for _, name := range files {
		from := filepath.Join(sourceRoot, name)

		to := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(to), 0o750); err != nil {
			t.Fatal(err)
		}

		data, err := os.ReadFile(from)
		if err != nil {
			t.Fatal(err)
		}

		if err := os.WriteFile(to, data, 0o644); err != nil { //nolint:gosec // test fixture
			t.Fatal(err)
		}
	}

	fromHeaders := filepath.Join(sourceRoot, generatedHeaders)

	toHeaders := filepath.Join(root, generatedHeaders)
	if err := copyTree(fromHeaders, toHeaders); err != nil {
		t.Fatal(err)
	}

	return root
}

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()

	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(path, []byte(content), 0o644); err != nil { //nolint:gosec // test fixture
		t.Fatal(err)
	}
}
