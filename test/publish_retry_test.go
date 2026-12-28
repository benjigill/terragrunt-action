package test

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The publish retry in src/main.sh is tested by running the real script with a
// stand-in terragrunt first on PATH. The stand-in replays the recorded output and
// exit code of each run (testdata/publish-retry) and counts its runs, so no
// network, cloud account or real terragrunt is involved.

const (
	publishRetryScript   = "../src/main.sh"
	publishRetryFixtures = "testdata/publish-retry"

	fixtureResourceRefused = "resource-refused.txt"
	fixtureLocalExecFail   = "local-exec-refused.txt"
	fixtureLocalExecStatus = "local-exec-refused-then-status.txt"
	fixtureSuccess         = "success.txt"
	fixtureOtherError      = "other-error.txt"
	fixtureRefusalAndOther = "refusal-and-other-error.txt"
	fixtureProgressLine    = "progress-line-refusal.txt"
	fixtureScriptRefusal   = "script-refusal.txt"
	fixtureUnclosedRefusal = "unclosed-refusal.txt"
)

// fakeTerragruntScript answers --version and otherwise replays the next recorded run.
const fakeTerragruntScript = `#!/bin/bash
if [[ "$1" == "--version" ]]; then
  echo "terragrunt version v0.98.0"
  exit 0
fi
count=$(cat "$FAKE_TG_STATE/runs" 2>/dev/null || echo 0)
count=$((count + 1))
echo "$count" > "$FAKE_TG_STATE/runs"
echo "$*" >> "$FAKE_TG_STATE/args"
pwd -P >> "$FAKE_TG_STATE/cwd"
if [[ ! -f "$FAKE_TG_STATE/run-$count.out" ]]; then
  echo "fake terragrunt: no recorded run $count" >&2
  exit 99
fi
cat "$FAKE_TG_STATE/run-$count.out"
exit "$(cat "$FAKE_TG_STATE/run-$count.code")"
`

// fakeCurlScript records the comment body the action posts.
const fakeCurlScript = `#!/bin/bash
for arg in "$@"; do
  case "$arg" in
    @*) cp "${arg#@}" "$FAKE_TG_STATE/comment-body.json" ;;
  esac
done
`

type publishRetryRun struct {
	fixture  string
	exitCode int
}

type publishRetryCase struct {
	name        string
	command     string
	runs        []publishRetryRun
	wantRuns    int
	wantExit    int
	wantRetries int
}

type publishRetryResult struct {
	stdout       string
	stderr       string
	exitCode     int
	runs         int
	githubOutput string
	comment      string
	hooks        string
}

func TestPublishRetryScenarios(t *testing.T) {
	t.Parallel()

	cases := []publishRetryCase{
		{
			name:        "the deployment resource is refused once",
			command:     "apply",
			runs:        []publishRetryRun{{fixtureResourceRefused, 1}, {fixtureSuccess, 0}},
			wantRuns:    2,
			wantExit:    0,
			wantRetries: 1,
		},
		{
			name:        "a publish script is refused once",
			command:     "apply",
			runs:        []publishRetryRun{{fixtureLocalExecFail, 1}, {fixtureSuccess, 0}},
			wantRuns:    2,
			wantExit:    0,
			wantRetries: 1,
		},
		{
			name:        "a publish script prints an exit status after the refusal",
			command:     "apply",
			runs:        []publishRetryRun{{fixtureLocalExecStatus, 1}, {fixtureSuccess, 0}},
			wantRuns:    2,
			wantExit:    0,
			wantRetries: 1,
		},
		{
			name:        "the limit is reached",
			command:     "apply",
			runs:        []publishRetryRun{{fixtureResourceRefused, 1}, {fixtureResourceRefused, 1}, {fixtureResourceRefused, 1}, {fixtureResourceRefused, 2}},
			wantRuns:    4,
			wantExit:    2,
			wantRetries: 3,
		},
		{
			name:     "another error",
			command:  "apply",
			runs:     []publishRetryRun{{fixtureOtherError, 1}},
			wantRuns: 1,
			wantExit: 1,
		},
		{
			name:     "the refusal and another error",
			command:  "apply",
			runs:     []publishRetryRun{{fixtureRefusalAndOther, 1}},
			wantRuns: 1,
			wantExit: 1,
		},
		{
			name:        "a retry fails for another reason",
			command:     "apply",
			runs:        []publishRetryRun{{fixtureResourceRefused, 1}, {fixtureOtherError, 5}},
			wantRuns:    2,
			wantExit:    5,
			wantRetries: 1,
		},
		{
			name:     "the message outside an error",
			command:  "apply",
			runs:     []publishRetryRun{{fixtureProgressLine, 1}},
			wantRuns: 1,
			wantExit: 1,
		},
		{
			name:     "the message in the failed script",
			command:  "apply",
			runs:     []publishRetryRun{{fixtureScriptRefusal, 1}},
			wantRuns: 1,
			wantExit: 1,
		},
		{
			name:     "no complete error block",
			command:  "apply",
			runs:     []publishRetryRun{{fixtureUnclosedRefusal, 1}},
			wantRuns: 1,
			wantExit: 1,
		},
		{
			name:     "a plan",
			command:  "plan",
			runs:     []publishRetryRun{{fixtureResourceRefused, 1}},
			wantRuns: 1,
			wantExit: 1,
		},
	}

	for _, c := range cases {
		c := c
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			res := runPublishRetry(t, c, false, false)
			assert.Equal(t, c.wantRuns, res.runs, "number of runs of the command")
			assert.Equal(t, c.wantExit, res.exitCode, "exit code of the action")
			assert.Equal(t, c.wantRetries, strings.Count(res.stdout, "::warning"), "warning annotations")
			assert.Equal(t, c.wantRetries, strings.Count(res.stderr, "Publish retry "), "log lines for retries")
			assert.Contains(t, res.githubOutput, fmt.Sprintf("tg_action_exit_code=%d\n", c.wantExit))
		})
	}
}

func TestPublishRetryReportsTheLastRun(t *testing.T) {
	t.Parallel()

	res := runPublishRetry(t, publishRetryCase{
		name:    "success after a retry",
		command: "apply",
		runs:    []publishRetryRun{{fixtureResourceRefused, 1}, {fixtureSuccess, 0}},
	}, false, false)

	assert.Equal(t, 2, res.runs)
	assert.Equal(t, 0, res.exitCode)
	assert.Contains(t, res.stdout, "::warning")
	assert.Contains(t, res.stderr, "Publish retry 1 of 3")
	assert.Contains(t, res.githubOutput, "tg_action_exit_code=0\n")
	assert.Contains(t, res.githubOutput, "tg_action_output=")
	assert.Contains(t, res.githubOutput, "Apply complete")
	assert.NotContains(t, res.githubOutput, "Error:")
}

func TestPublishRetryCommentHoldsTheLastRun(t *testing.T) {
	t.Parallel()

	res := runPublishRetry(t, publishRetryCase{
		name:    "comment after a retry",
		command: "apply",
		runs:    []publishRetryRun{{fixtureResourceRefused, 1}, {fixtureSuccess, 0}},
	}, true, false)

	assert.Equal(t, 2, res.runs)
	assert.Contains(t, res.comment, "Apply complete")
	assert.NotContains(t, res.comment, "Error:")
}

func TestPublishRetryRunsHooksOnce(t *testing.T) {
	t.Parallel()

	res := runPublishRetry(t, publishRetryCase{
		name:    "hooks around a retry",
		command: "apply",
		runs:    []publishRetryRun{{fixtureResourceRefused, 1}, {fixtureSuccess, 0}},
	}, false, true)

	assert.Equal(t, 2, res.runs)
	assert.Equal(t, "pre\npost\n", res.hooks)
}

// runPublishRetry runs the real main.sh in a temporary directory whose terragrunt
// directory is relative (INPUT_TG_DIR=unit, with unit a child of the working directory).
func runPublishRetry(t *testing.T, c publishRetryCase, comment bool, hooks bool) publishRetryResult {
	t.Helper()

	root := t.TempDir()
	binDir := filepath.Join(root, "bin")
	state := filepath.Join(root, "state")
	unitDir := filepath.Join(root, "unit")
	for _, dir := range []string{binDir, state, unitDir} {
		require.NoError(t, os.MkdirAll(dir, 0o755))
	}
	writeExecutable(t, filepath.Join(binDir, "terragrunt"), fakeTerragruntScript)
	writeExecutable(t, filepath.Join(binDir, "curl"), fakeCurlScript)

	for i, run := range c.runs {
		data, err := os.ReadFile(filepath.Join(publishRetryFixtures, run.fixture))
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(state, fmt.Sprintf("run-%d.out", i+1)), data, 0o644))
		require.NoError(t, os.WriteFile(filepath.Join(state, fmt.Sprintf("run-%d.code", i+1)), []byte(strconv.Itoa(run.exitCode)), 0o644))
	}

	githubOutput := filepath.Join(root, "github-output")
	require.NoError(t, os.WriteFile(githubOutput, nil, 0o644))

	script, err := filepath.Abs(publishRetryScript)
	require.NoError(t, err)

	commentFlag := "0"
	if comment {
		commentFlag = "1"
	}
	env := publishRetryInheritedEnv()
	env = append(env,
		"PATH="+binDir+string(os.PathListSeparator)+os.Getenv("PATH"),
		"FAKE_TG_STATE="+state,
		"INPUT_TG_COMMAND="+c.command,
		"INPUT_TG_DIR=unit",
		"INPUT_TG_COMMENT="+commentFlag,
		"INPUT_TG_COMMENT_URL=https://api.example.invalid/comments/1",
		"GITHUB_OUTPUT="+githubOutput,
		"GITHUB_TOKEN=test-token",
		"PUBLISH_RETRY_DELAY_SECONDS=0",
	)
	if hooks {
		env = append(env,
			`INPUT_PRE_EXEC_1=echo pre >> "$FAKE_TG_STATE/hooks"`,
			`INPUT_POST_EXEC_1=echo post >> "$FAKE_TG_STATE/hooks"`,
		)
	}

	cmd := exec.Command("bash", script)
	cmd.Dir = root
	cmd.Env = env
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	exitCode := 0
	if err := cmd.Run(); err != nil {
		var exitErr *exec.ExitError
		require.ErrorAs(t, err, &exitErr, "main.sh did not run: %v", err)
		exitCode = exitErr.ExitCode()
	}

	res := publishRetryResult{
		stdout:       stdout.String(),
		stderr:       stderr.String(),
		exitCode:     exitCode,
		githubOutput: readPublishRetryFile(t, githubOutput),
		comment:      readPublishRetryFile(t, filepath.Join(state, "comment-body.json")),
		hooks:        readPublishRetryFile(t, filepath.Join(state, "hooks")),
	}
	if runs := strings.TrimSpace(readPublishRetryFile(t, filepath.Join(state, "runs"))); runs != "" {
		res.runs, err = strconv.Atoi(runs)
		require.NoError(t, err)
	}

	// every run starts in the terragrunt directory, and carries the same arguments
	wantDir, err := filepath.EvalSymlinks(unitDir)
	require.NoError(t, err)
	wantArgs := c.command
	if c.command == "apply" {
		wantArgs = "apply -auto-approve"
	}
	for _, cwd := range strings.Split(strings.TrimSpace(readPublishRetryFile(t, filepath.Join(state, "cwd"))), "\n") {
		assert.Equal(t, wantDir, cwd, "run directory")
	}
	for _, args := range strings.Split(strings.TrimSpace(readPublishRetryFile(t, filepath.Join(state, "args"))), "\n") {
		assert.Equal(t, wantArgs, args, "run arguments")
	}
	return res
}

func publishRetryInheritedEnv() []string {
	var env []string
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "INPUT_") || strings.HasPrefix(kv, "GITHUB_") ||
			strings.HasPrefix(kv, "FAKE_TG_") || strings.HasPrefix(kv, "PUBLISH_RETRY_") {
			continue
		}
		env = append(env, kv)
	}
	return env
}

func writeExecutable(t *testing.T, path, content string) {
	t.Helper()
	require.NoError(t, os.WriteFile(path, []byte(content), 0o755))
}

func readPublishRetryFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return ""
	}
	require.NoError(t, err)
	return string(data)
}
