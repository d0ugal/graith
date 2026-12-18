package release

import (
	"encoding/json"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"testing"

	yaml "go.yaml.in/yaml/v3"
)

func loadStableReleaseWorkflow(t *testing.T) devReleaseWorkflow {
	t.Helper()

	data := mustReadReleaseFile(t, ".github/workflows/goreleaser.yml")

	var workflow devReleaseWorkflow

	if err := yaml.Unmarshal(data, &workflow); err != nil {
		t.Fatalf("parse stable release workflow: %v", err)
	}

	return workflow
}

func TestStableReleaseWorkflowBuildsBeforeOneControlledPublisher(t *testing.T) {
	workflow := loadStableReleaseWorkflow(t)
	for _, event := range []string{"push", "pull_request"} {
		if _, ok := workflow.Events[event]; !ok {
			t.Errorf("stable workflow has no %q validation path", event)
		}
	}

	if len(workflow.Permissions) != 1 || workflow.Permissions["contents"] != "read" {
		t.Errorf("stable workflow top-level permissions = %#v, want contents:read", workflow.Permissions)
	}

	wantNeeds := map[string]workflowNeeds{
		"changes":         nil,
		"release-context": {"changes"},
		"build-darwin":    {"release-context"},
		"build-linux":     {"release-context"},
		"execute-linux":   {"release-context", "build-linux"},
		"assemble-stable": {"release-context", "build-darwin", "build-linux", "execute-linux"},
		"attest-stable":   {"release-context", "assemble-stable"},
		"publish-stable":  {"release-context", "assemble-stable", "attest-stable"},
	}
	for name, want := range wantNeeds {
		job, ok := workflow.Jobs[name]
		if !ok {
			t.Errorf("stable workflow has no %q job", name)
			continue
		}

		if !slices.Equal(job.Needs, want) {
			t.Errorf("%s needs = %v, want %v", name, job.Needs, want)
		}
	}

	if len(workflow.Jobs) != len(wantNeeds) {
		t.Errorf("stable workflow jobs = %d, want controlled set %d", len(workflow.Jobs), len(wantNeeds))
	}

	if workflow.Jobs["publish-stable"].If != "github.event_name == 'push'" {
		t.Fatal("stable publisher is not restricted to real tag events")
	}
}

func TestStableReleaseWorkflowVerifiesFinalPackagesOnActualArchitectures(t *testing.T) {
	workflow := loadStableReleaseWorkflow(t)
	build := workflow.Jobs["build-linux"]
	execute := workflow.Jobs["execute-linux"]

	if build.RunsOn != "ubuntu-24.04" {
		t.Errorf("Linux materializer runner = %q", build.RunsOn)
	}

	if len(build.Strategy.Matrix.Include) != 2 || len(execute.Strategy.Matrix.Include) != 2 {
		t.Fatal("stable Linux build/execute matrices do not cover two architectures")
	}

	runners := make(map[string]string)

	for _, lane := range execute.Strategy.Matrix.Include {
		runners[lane["goarch"]] = lane["runner"]
	}

	if runners["amd64"] != "ubuntu-24.04" || runners["arm64"] != "ubuntu-24.04-arm" {
		t.Errorf("actual-architecture runners = %#v", runners)
	}

	buildVerification := workflowStep(build, "Verify archive and every package final byte").Run
	execution := workflowStep(execute, "Reverify and exercise release-shaped bytes").Run

	for _, script := range []string{buildVerification, execution} {
		for _, required := range []string{
			"verify-linux-release-bundle", ".deb", ".rpm", ".apk",
			"RELEASE_REVISION",
		} {
			if !strings.Contains(script, required) {
				t.Errorf("Linux final-byte validation missing %q", required)
			}
		}
	}

	if !strings.Contains(buildVerification, "GRAITH_SPDX_VALIDATOR_JAR") ||
		!strings.Contains(execution, "install-spdx-validator") {
		t.Fatal("Linux build and execution lanes do not independently validate SPDX")
	}

	for _, required := range []string{
		"TestLibghosttyDaemonLifecycle", "TestLibghosttyHistoricalPreRemovalUpgrade",
		"GRAITH_LIBGHOSTTY_HISTORICAL_UPGRADE_BINARY", "-race", "releaseartifact",
	} {
		if !strings.Contains(execution, required) {
			t.Errorf("actual-architecture lifecycle validation missing %q", required)
		}
	}

	if strings.Contains(execution, "TestLibghosttyCharmToNativeUpgrade") ||
		strings.Contains(execution, "GRAITH_LIBGHOSTTY_UPGRADE_FROM_BINARY") {
		t.Fatal("release execution still references the removed Charm upgrade fixture")
	}
}

func TestStablePublisherStagesDraftAndPublishesOnlyCompleteSet(t *testing.T) {
	workflow := loadStableReleaseWorkflow(t)
	if strings.Contains(string(mustReadReleaseFile(t, ".github/workflows/goreleaser.yml")), "darwin_amd64") {
		t.Fatal("stable workflow still contains an unsupported Darwin amd64 path")
	}

	assemble := workflowStep(workflow.Jobs["assemble-stable"], "Verify same-revision manifests and exact output set").Run

	for _, required := range []string{
		"darwin_arm64.tar.gz",
		"linux_amd64.tar.gz", "linux_arm64.tar.gz",
		"linux_amd64.deb", "linux_amd64.rpm", "linux_amd64.apk",
		"linux_arm64.deb", "linux_arm64.rpm", "linux_arm64.apk",
		`test "$(wc -l <checksums.txt)" -eq 9`,
	} {
		if !strings.Contains(assemble, required) {
			t.Errorf("stable aggregation missing %q", required)
		}
	}

	if strings.Contains(assemble, "darwin_amd64") {
		t.Fatal("stable aggregation still accepts an unsupported Darwin amd64 artifact")
	}

	publisher := workflow.Jobs["publish-stable"]
	combined := make([]string, 0, len(publisher.Steps))

	for _, step := range publisher.Steps {
		combined = append(combined, step.Name+"\n"+step.Run)
	}

	text := strings.Join(combined, "\n")

	targetCommitCheck := `test "$(jq -er '.target_commitish' <<<"$release")" = "$RELEASE_REVISION"`
	draftRead := `draft="$(jq -r '.draft' <<<"$release")"`
	releaseLookup := `gh release view "$RELEASE_TAG"`

	for _, required := range []string{
		draftRead, `case "$draft" in true|false)`, "unexpected=", "cmp \"$existing/$name\" \"dist/$name\"",
		"gh attestation verify", "--source-digest", "gh release upload",
		"render-stable-homebrew.sh", "publish-linux-repositories.sh",
		"render-stable-aur.sh", "gh release download", "--draft=false", "homebrew-tap/graith.rb",
		releaseLookup, targetCommitCheck,
		`test "$(find "$remote" -maxdepth 1 -type f | wc -l)" -eq 10`,
		"if [ \"$draft\" = false ]", "Publish prepared Homebrew formula",
	} {
		if !strings.Contains(text, required) {
			t.Errorf("stable publisher missing %q", required)
		}
	}

	if count := strings.Count(text, releaseLookup); count != 4 {
		t.Errorf("stable publisher should read the release before verification, staging, post-upload confirmation, and exposure, got %d reads", count)
	}

	if count := strings.Count(text, targetCommitCheck); count != 4 {
		t.Errorf("stable publisher should bind every release read to the release revision, got %d checks", count)
	}

	if strings.Contains(text, `draft="$(jq -er '.draft'`) {
		t.Fatal("stable publisher treats draft=false as a jq failure instead of a supported rerun state")
	}

	if strings.Contains(text, "gh release create") || strings.Contains(text, "--clobber") {
		t.Fatal("stable publisher can replace or create an uncontrolled release")
	}

	if strings.Contains(text, "releases/tags/$RELEASE_TAG") {
		t.Fatal("stable publisher uses a REST tag lookup that cannot see draft releases before publication")
	}

	if strings.Contains(text, "homebrew-tap/Formula/graith.rb") {
		t.Fatal("stable publisher renders to a Formula/ subdirectory that does not exist in d0ugal/homebrew-tap")
	}

	if strings.Contains(text, `test "$(find "$remote" -maxdepth 1 -type f | wc -l)" -eq 11`) {
		t.Fatal("stable publisher still expects an unsupported Darwin amd64 release asset")
	}

	if strings.Index(text, "gh release upload") > strings.LastIndex(text, "gh release download") ||
		strings.LastIndex(text, "gh release download") > strings.LastIndex(text, "--draft=false") {
		t.Fatal("stable publisher does not stage, reverify, then expose the draft")
	}

	exposeAt := strings.LastIndex(text, "--draft=false")
	for _, mutation := range []string{"scripts/publish-push.sh", "git -C aur-package push"} {
		if strings.LastIndex(text, mutation) <= exposeAt {
			t.Errorf("downstream mutation %q can run before public release bytes exist", mutation)
		}
	}
}

func TestStableRPMBytesAreFinalBeforeChecksumAndAttestation(t *testing.T) {
	workflow := loadStableReleaseWorkflow(t)
	steps := workflow.Jobs["attest-stable"].Steps
	signAt, verifyAt, attestAt, uploadAt := -1, -1, -1, -1

	for index, step := range steps {
		switch {
		case step.Name == "Apply configured RPM signatures before checksums and provenance":
			signAt = index

			for _, required := range []string{
				"rpm --addsign", "sha256sum", "GPG_PRIVATE_KEY", "GPG_PASSPHRASE",
				"key_created_epoch", "--passphrase-file", "GPG signing preflight failed",
				"rpm_output", "RPM signing failed",
			} {
				if !strings.Contains(step.Run+strings.Join([]string{step.Env["GPG_PRIVATE_KEY"], step.Env["GPG_PASSPHRASE"]}, "\n"), required) {
					t.Errorf("RPM finalization missing %q", required)
				}
			}
		case step.Name == "Reverify finalized Linux package contents":
			verifyAt = index
		case strings.Contains(step.Uses, "actions/attest@"):
			attestAt = index
		case step.Name == "Upload final signed/checksummed stable release":
			uploadAt = index
		}
	}

	if signAt < 0 || verifyAt <= signAt || attestAt <= verifyAt || uploadAt <= attestAt {
		t.Fatalf("RPM finalization/verification/attestation/upload order = %d/%d/%d/%d", signAt, verifyAt, attestAt, uploadAt)
	}

	publishScript := string(mustReadReleaseFile(t, "scripts/publish-linux-repositories.sh"))
	if strings.Contains(publishScript, "rpm --addsign") || !strings.Contains(publishScript, "signatures OK") {
		t.Fatal("apt/yum publisher mutates finalized RPM bytes or does not require their signature")
	}
}

func TestStableRPMSigningImportsVerifierKeyIntoInvokerDatabase(t *testing.T) {
	workflow := loadStableReleaseWorkflow(t)
	step := workflowStep(workflow.Jobs["attest-stable"], "Apply configured RPM signatures before checksums and provenance")
	script := step.Run

	exportAt := strings.Index(script, `gpg --armor --export "$key_id" >"${RUNNER_TEMP}/graith.asc"`)
	importAt := strings.Index(script, `if ! import_output="$(rpm --import "${RUNNER_TEMP}/graith.asc" 2>&1)"; then`)
	signAt := strings.Index(script, `rpm --addsign "$package"`)
	checkAt := strings.Index(script, `rpm --checksig "$package"`)

	if exportAt < 0 || importAt <= exportAt || signAt <= importAt || checkAt <= signAt {
		t.Fatalf("RPM key import/sign/check order = %d/%d/%d/%d", exportAt, importAt, signAt, checkAt)
	}

	rootImport := regexp.MustCompile(`(?m)^\s*[^#\n]*sudo\b[^\n]*(?:rpm|rpmkeys)\s+--import\s+"?\$\{RUNNER_TEMP\}/graith\.asc"?`)
	if rootImport.MatchString(script) {
		t.Fatal("stable RPM verification imports the public key as root, but rpm --checksig uses the invoking user's RPM key database")
	}

	publishScript := string(mustReadReleaseFile(t, "scripts/publish-linux-repositories.sh"))

	publishRootImport := regexp.MustCompile(`(?m)^\s*[^#\n]*sudo\b[^\n]*(?:rpm|rpmkeys)\s+--import\s+"\$repository/gpg/graith\.asc"`)
	if publishRootImport.MatchString(publishScript) {
		t.Fatal("repository RPM verification imports the public key as root, but rpm --checksig uses the invoking user's RPM key database")
	}
}

func TestStableRPMSigningSetupFailuresAreDiagnostic(t *testing.T) {
	workflow := loadStableReleaseWorkflow(t)
	step := workflowStep(workflow.Jobs["attest-stable"], "Apply configured RPM signatures before checksums and provenance")
	script := step.Run

	if script == "" {
		t.Fatal("stable RPM signing step not found")
	}

	for _, want := range []string{
		`Could not list imported GPG secret keys`,
		`Imported GPG_PRIVATE_KEY did not expose a primary secret key record`,
		`Could not resolve commit time for RELEASE_REVISION=$RELEASE_REVISION`,
		`Commit time for RELEASE_REVISION=$RELEASE_REVISION is not a positive Unix epoch`,
		`signing_key_metadata="$(gpg --list-secret-keys --with-colons "$key_id"`,
		`/^(sec|ssb):/ && $12 ~ /[sS]/ && $6 ~ /^[1-9][0-9]*$/`,
		`Could not determine GPG signing key creation time from imported secret key metadata`,
		`signing_epoch=$((key_created_epoch + 1))`,
		`keygrip_listing="$(gpg --with-keygrip --list-secret-keys --with-colons "$key_id"`,
		`Could not inspect GPG keygrips for imported signing key $key_id`,
		`preset_output="$(printf '%s\n' "$keygrip_listing"`,
		`Could not preset GPG passphrase for imported signing key $key_id`,
		`Could not import the RPM verification key into the invoking user's RPM database`,
		`Could not verify RPM signature for $(basename "$package")`,
		`RPM signature verification did not report signatures OK for $(basename "$package")`,
		`Expected 9 finalized release artifacts in dist, found ${#artifacts[@]}`,
	} {
		if !strings.Contains(script, want) {
			t.Errorf("RPM signing setup script missing %q", want)
		}
	}

	publishStepScript := workflowStep(workflow.Jobs["publish-stable"], "Prepare signed apt/yum repository inputs").Run
	if publishStepScript == "" {
		t.Fatal("stable repository publication setup step not found")
	}

	for _, want := range []string{
		`Could not list imported GPG secret keys for repository publication`,
		`Imported GPG_PRIVATE_KEY did not expose a primary secret key record for repository publication`,
	} {
		if !strings.Contains(publishStepScript, want) {
			t.Errorf("repository publication signing setup missing %q", want)
		}
	}

	publishScript := string(mustReadReleaseFile(t, "scripts/publish-linux-repositories.sh"))
	for _, want := range []string{
		`signature="$(rpm --checksig "$package" 2>&1)"`,
		`repository RPM signature verification failed`,
		`repository RPM is not already signature-verified`,
	} {
		if !strings.Contains(publishScript, want) {
			t.Errorf("repository publication script missing %q", want)
		}
	}
}

func TestStableLinuxArchiveAndPackagesCarryNativeEvidence(t *testing.T) {
	data := string(mustReadReleaseFile(t, ".goreleaser-linux.yaml"))
	for _, required := range []string{
		"package-linux", "libghostty-native.spdx.json",
		"THIRD_PARTY_NOTICES.libghostty.md", "/usr/share/doc/graith/",
		"formats:\n      - deb\n      - rpm\n      - apk",
		"env CGO_ENABLED=0 CC=cc go run", "-extldflags=-Wl,--strip-debug",
	} {
		if !strings.Contains(data, required) {
			t.Errorf("stable Linux packaging config missing %q", required)
		}
	}

	verifier := string(mustReadReleaseFile(t, "scripts/libghostty-native.sh"))
	for _, required := range []string{
		"verify_linux_release_bundle", "cmp \"$archive_root/gr\" \"$binary_path\"",
		"package payload is incomplete or outside its allowlist",
		"verify_candidate_privacy", "verify_candidate_spdx",
		"rpm_payload=\"$staging/rpm-payload.cpio\"",
		"cpio -it --quiet --absolute-filenames <\"$rpm_payload\"",
		"cpio -idm --quiet --no-absolute-filenames <\"$rpm_payload\"",
		`normalize_rpm_listing <<<"$package_listing"`,
		"stable Linux rpm contains a non-canonical member",
	} {
		if !strings.Contains(verifier, required) {
			t.Errorf("stable Linux final-byte verifier missing %q", required)
		}
	}

	if strings.Contains(verifier, "rpm2cpio \"$rpm\" | cpio") {
		t.Fatal("stable Linux verifier trusts rpm2cpio's unsigned-package pipeline status")
	}
}

func TestReleasePleaseCreatesStableTagsAsDrafts(t *testing.T) {
	data := mustReadReleaseFile(t, ".release-please-config.json")

	var config struct {
		Packages map[string]struct {
			Draft            bool `json:"draft"`
			ForceTagCreation bool `json:"force-tag-creation"`
		} `json:"packages"`
	}
	if err := json.Unmarshal(data, &config); err != nil {
		t.Fatal(err)
	}

	if !config.Packages["."].Draft {
		t.Fatal("release-please must create a draft before the stable publisher stages assets")
	}

	if !config.Packages["."].ForceTagCreation {
		t.Fatal("release-please drafts must still create the tag that triggers the stable workflow")
	}
}

func TestStableWorkflowDoesNotCoalesceDistinctTags(t *testing.T) {
	const perRefConcurrency = "group: stable-release-${{ github.event_name == 'push' && github.ref || github.event.pull_request.number }}"

	data := string(mustReadReleaseFile(t, ".github/workflows/goreleaser.yml"))
	if !strings.Contains(data, perRefConcurrency) {
		t.Fatal("stable workflow must keep distinct tag builds in distinct top-level concurrency groups")
	}

	if strings.Contains(data, "github.event_name == 'push' && 'publish'") {
		t.Fatal("stable workflow coalesces distinct tag builds before the serialized publisher")
	}

	if !strings.Contains(data, "group: stable-publisher\n      cancel-in-progress: false\n      queue: max") {
		t.Fatal("stable publisher must retain every distinct tag in its serialized queue")
	}

	var workflow struct {
		Jobs map[string]struct {
			Concurrency struct {
				Group            string `yaml:"group"`
				CancelInProgress bool   `yaml:"cancel-in-progress"`
				Queue            string `yaml:"queue"`
			} `yaml:"concurrency"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal([]byte(data), &workflow); err != nil {
		t.Fatal(err)
	}

	publisher := workflow.Jobs["publish-stable"].Concurrency
	if publisher.Group != "stable-publisher" || publisher.CancelInProgress || publisher.Queue != "max" {
		t.Fatalf("stable publisher concurrency policy = %#v", publisher)
	}

	actionlintConfig := string(mustReadReleaseFile(t, ".github/actionlint.yaml"))
	if strings.Count(actionlintConfig, "ignore:") != 1 || strings.Count(actionlintConfig, "unexpected key \"queue\"") != 1 {
		t.Fatal("actionlint's queue-schema waiver must remain single and narrowly scoped")
	}

	if !strings.Contains(actionlintConfig, ".github/workflows/goreleaser.yml:") ||
		!strings.Contains(actionlintConfig, "https://github.com/rhysd/actionlint/pull/654") {
		t.Fatal("actionlint's queue-schema waiver must stay scoped and linked to its upstream removal condition")
	}
}

func TestStableRenderersRejectIncompleteChecksums(t *testing.T) {
	checksums := t.TempDir() + "/checksums.txt"
	if err := os.WriteFile(checksums, []byte(strings.Repeat("a", 64)+"  graith_0.70.0_linux_amd64.tar.gz\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	for _, script := range []string{"render-stable-homebrew.sh", "render-stable-aur.sh"} {
		output := t.TempDir()
		if script == "render-stable-homebrew.sh" {
			output += "/graith.rb"
		}

		command := exec.Command(releaseRootPath("scripts", script), "0.70.0", checksums, output)
		if data, err := command.CombinedOutput(); err == nil || !strings.Contains(string(data), "expected exactly one SHA-256") {
			t.Errorf("%s accepted incomplete checksums: %v: %s", script, err, data)
		}
	}
}
