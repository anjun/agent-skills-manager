package outdated

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/anj/agent-skills-manager/internal/knownsource"
	"github.com/anj/agent-skills-manager/internal/scan"
	"github.com/anj/agent-skills-manager/internal/skilllock"
)

func TestDWSReleaseLayout(t *testing.T) {
	const repo = "/repos/DingTalk-Real-AI/dingtalk-workspace-cli"
	const md = "---\nname: dingtalk-tag\nmetadata:\n  requires:\n    bins: [dws]\n---\n"
	var releases, trees atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case repo + "/releases/latest":
			releases.Add(1)
			io.WriteString(w, `{"tag_name":"v1.0.74"}`)
		case repo + "/git/trees/v1.0.74":
			trees.Add(1)
			json.NewEncoder(w).Encode(map[string]any{"tree": []map[string]string{
				{"type": "blob", "path": "skills/multi/dingtalk-shared/SKILL.md", "sha": "shared"},
				{"type": "blob", "path": "skills/multi/dingtalk-tag/SKILL.md", "sha": knownsource.GitBlobSHA1Bytes([]byte(md))},
			}})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	t.Setenv("GITHUB_TOKEN", "test")
	old := skilllock.HTTPClient
	skilllock.HTTPClient = &http.Client{Transport: rewriteHost{base: srv.URL}}
	t.Cleanup(func() { skilllock.HTTPClient = old })
	cache := skilllock.NewTreeCache()
	for _, tc := range []struct {
		name, body string
		want       Status
	}{
		{"dws", "---\nname: dws\ncli_version: 1\n---\n", StatusOutdated},
		{"dingtalk-tag", md, StatusCurrent},
		{"dingtalk-tag", md + "local change", StatusOutdated},
		{"dingtalk-chat", strings.ReplaceAll(md, "dingtalk-tag", "dingtalk-chat"), StatusError},
	} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(tc.body), 0644); err != nil {
			t.Fatal(err)
		}
		got := checkOne(scan.Entry{Name: tc.name, Path: dir}, dir, nil, cache, nil)
		if got.Status != tc.want || got.Provenance != ProvKnown || (tc.name == "dws" && !strings.Contains(got.Message, "dingtalk-")) {
			t.Errorf("%s: want %s, got %+v", tc.name, tc.want, got)
		}
	}
	if releases.Load() != 1 || trees.Load() != 1 {
		t.Fatalf("release requests=%d, tree requests=%d", releases.Load(), trees.Load())
	}
}

func TestDWSBundleUpdate(t *testing.T) {
	report := &Result{Entries: []Entry{
		{Name: "dingtalk-chat", Status: StatusOutdated, Provenance: ProvKnown},
		{Name: "dingtalk-tag", Status: StatusOutdated, Provenance: ProvKnown},
		{Name: "other", Status: StatusOutdated, Provenance: ProvGit},
	}}
	var calls []string
	opt := UpdateOptions{
		Names: []string{"dws"}, Yes: true, Stdout: io.Discard,
		LookPath: func(name string) (string, error) { return name, nil },
		RunCmd: func(dir, name string, args ...string) (string, error) {
			calls = append(calls, name+" "+strings.Join(args, " "))
			return "", nil
		},
	}
	const upgrade = "dws upgrade -y --skip-skills"
	check := func(target string) {
		t.Helper()
		calls = nil
		got := ApplyUpdates(report, opt)
		if got.Updated != 1 || !slices.Equal(calls, []string{upgrade, "dws skill setup --mode multi --target " + target + " --yes"}) {
			t.Fatalf("calls=%v result=%+v", calls, got)
		}
	}
	check("agents")
	report.Entries = append(report.Entries, Entry{Name: "dws", Status: StatusOutdated, Provenance: ProvKnown})
	check("all")
	opt.RunCmd = func(dir, name string, args ...string) (string, error) {
		if args[0] != "upgrade" {
			t.Fatal("setup should not run with a stale CLI")
		}
		return "", errors.New("upgrade failed")
	}
	if got := ApplyUpdates(report, opt); got.Failed != 1 {
		t.Fatalf("result=%+v", got)
	}
}
