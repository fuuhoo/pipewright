package build

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing/object"
)

// makeCloneSource 造一个本地源仓库(两次提交),返回路径与第二次提交的完整 sha。
func makeCloneSource(t *testing.T) (string, string) {
	t.Helper()
	dir := t.TempDir()
	repo, err := gogit.PlainInit(dir, false)
	if err != nil {
		t.Fatalf("init: %v", err)
	}
	wt, err := repo.Worktree()
	if err != nil {
		t.Fatalf("worktree: %v", err)
	}
	sig := &object.Signature{Name: "t", Email: "t@x", When: time.Now()}
	commit := func(name, content, msg string) string {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
		if _, err := wt.Add(name); err != nil {
			t.Fatalf("add %s: %v", name, err)
		}
		h, cerr := wt.Commit(msg, &gogit.CommitOptions{Author: sig})
		if cerr != nil {
			t.Fatalf("commit %s: %v", name, cerr)
		}
		return h.String()
	}
	commit("README.md", "v1", "first commit")
	h2 := commit("v2.txt", "second", "add v2.txt")
	return dir, h2
}

// 平台自己记录/回填的提交是 7 位短 sha,触发里也常见短 sha;必须能检出,而不是静默洗成全零。
func TestClonerResolvesShortSHA(t *testing.T) {
	src, full := makeCloneSource(t)
	c := &Cloner{allowInsecure: true}
	ws := filepath.Join(t.TempDir(), "ws")

	res, err := c.Clone(context.Background(), src, "", "", "", full[:7], ws)
	if err != nil {
		t.Fatalf("短 sha 克隆: %v", err)
	}
	if res.CommitShort != full[:7] {
		t.Fatalf("CommitShort = %q, want %q", res.CommitShort, full[:7])
	}
	if res.CommitSubject != "add v2.txt" {
		t.Fatalf("CommitSubject = %q, want %q", res.CommitSubject, "add v2.txt")
	}
	if data, rerr := os.ReadFile(filepath.Join(ws, "v2.txt")); rerr != nil || string(data) != "second" {
		t.Fatalf("工作区应检出短 sha 对应的提交: %v", rerr)
	}
}

func TestClonerAcceptsFullSHAAndRejectsUnknown(t *testing.T) {
	src, full := makeCloneSource(t)
	c := &Cloner{allowInsecure: true}

	ws := filepath.Join(t.TempDir(), "ws")
	res, err := c.Clone(context.Background(), src, "", "", "", full, ws)
	if err != nil {
		t.Fatalf("完整 sha 克隆: %v", err)
	}
	if res.CommitShort != full[:7] {
		t.Fatalf("CommitShort = %q, want %q", res.CommitShort, full[:7])
	}

	_, err = c.Clone(context.Background(), src, "", "", "", "0123456789abcdef0123456789abcdef01234567", filepath.Join(t.TempDir(), "bad"))
	if !errors.Is(err, ErrCloneFailed) {
		t.Fatalf("不存在的提交应映射 ErrCloneFailed, got %v", err)
	}
}
