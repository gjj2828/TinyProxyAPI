package logfile

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestToCRLF(t *testing.T) {
	cases := []struct{ in, want string }{
		{"a\nb\n", "a\r\nb\r\n"},
		{"a\r\nb\r\n", "a\r\nb\r\n"},
		{"a\nb\r\nc\r", "a\r\nb\r\nc\r\n"},
		{"abc", "abc"},
		{"", ""},
	}
	for _, c := range cases {
		if got := ToCRLF(c.in); got != c.want {
			t.Errorf("ToCRLF(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestStartupMarkerFormat(t *testing.T) {
	got := StartupMarker(time.Date(2026, 11, 5, 12, 0, 0, 0, time.Local))
	want := "===== TinyProxyAPI started 2026-11-05 12:00:00 =====\r\n"
	if got != want {
		t.Errorf("StartupMarker = %q, want %q", got, want)
	}
}

func TestWriterRotatesBySize(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "tinyproxyapi.log")
	w, err := New(path, 100, 3)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()

	if _, err := w.Write([]byte(strings.Repeat("a", 60))); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte(strings.Repeat("b", 60))); err != nil {
		t.Fatal(err)
	}

	bak, err := os.ReadFile(path + ".1")
	if err != nil {
		t.Fatalf("backup .1 missing: %v", err)
	}
	if len(bak) != 60 || !strings.HasPrefix(string(bak), "a") {
		t.Errorf("backup .1 = %q, want 60 bytes of 'a'", bak)
	}
	cur, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(cur) != 60 || !strings.HasPrefix(string(cur), "b") {
		t.Errorf("current = %q, want 60 bytes of 'b'", cur)
	}
}

func TestWriterKeepsAtMostKeepFiles(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "tinyproxyapi.log")
	w, err := New(path, 50, 3)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()

	for i := 0; i < 20; i++ {
		if _, err := w.Write([]byte(strings.Repeat("x", 40))); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(path + ".3"); !os.IsNotExist(err) {
		t.Errorf("keep=3 时不应存在 %s.3", path)
	}
	if _, err := os.Stat(path + ".2"); err != nil {
		t.Errorf("keep=3 时应存在 %s.2: %v", path, err)
	}
}

func TestWriterSetLimitsAppliesAtNextRotation(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "tinyproxyapi.log")
	w, err := New(path, 1<<20, 3)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()

	if _, err := w.Write([]byte(strings.Repeat("a", 10))); err != nil {
		t.Fatal(err)
	}
	w.SetLimits(20, 3)
	if _, err := w.Write([]byte(strings.Repeat("b", 20))); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(path + ".1"); err != nil {
		t.Errorf("SetLimits 后应在下次轮转生效，缺 %s.1: %v", path, err)
	}
}

func TestNewFailsWhenDirNotCreatable(t *testing.T) {
	dir := t.TempDir()
	blocker := filepath.Join(dir, "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}
	// blocker 是普通文件，不能当目录用
	if _, err := New(filepath.Join(blocker, "sub", "tinyproxyapi.log"), 1024, 3); err == nil {
		t.Error("目录不可创建时 New 应返回错误")
	}
}

func TestDefaultPathIsAbsolute(t *testing.T) {
	p, err := DefaultPath()
	if err != nil {
		t.Fatal(err)
	}
	if !filepath.IsAbs(p) {
		t.Errorf("DefaultPath 必须返回绝对路径，得到 %q", p)
	}
	if filepath.Base(p) != "tinyproxyapi.log" {
		t.Errorf("DefaultPath 文件名应为 tinyproxyapi.log，得到 %q", filepath.Base(p))
	}
}
