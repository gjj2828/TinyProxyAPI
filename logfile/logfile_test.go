package logfile

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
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

// TestDefaultDirEnvHomeOverride 验证 TINYPROXYAPI_HOME 设为非空时，
// DefaultDir / DefaultPath 把日志搬到该目录下（结构不变：<root>/.tinyproxyapi/logs/…），
// 用于并行跑多个实例（如 worktree 验收）时的隔离。
func TestDefaultDirEnvHomeOverride(t *testing.T) {
	root := t.TempDir()
	t.Setenv("TINYPROXYAPI_HOME", root)

	dir, err := DefaultDir()
	if err != nil {
		t.Fatalf("DefaultDir 返回错误: %v", err)
	}
	wantDir := filepath.Join(root, ".tinyproxyapi", "logs")
	if dir != wantDir {
		t.Errorf("TINYPROXYAPI_HOME 应被优先采用\n期望: %s\n实际: %s", wantDir, dir)
	}

	p, perr := DefaultPath()
	if perr != nil {
		t.Fatalf("DefaultPath 返回错误: %v", perr)
	}
	wantPath := filepath.Join(wantDir, "tinyproxyapi.log")
	if p != wantPath {
		t.Errorf("日志路径应随 DefaultDir 一起搬家\n期望: %s\n实际: %s", wantPath, p)
	}
}

// TestDefaultDirEmptyEnvHomeFallsBack 是守卫测试：环境变量未设置或置空时，
// 行为必须与引入该变量之前完全一致（真实家目录优先）。
func TestDefaultDirEmptyEnvHomeFallsBack(t *testing.T) {
	home, herr := os.UserHomeDir()
	if herr != nil || home == "" {
		t.Skipf("当前环境取不到家目录，跳过: err=%v", herr)
	}
	t.Setenv("TINYPROXYAPI_HOME", "")

	dir, err := DefaultDir()
	if err != nil {
		t.Fatalf("DefaultDir 返回错误: %v", err)
	}
	want := filepath.Join(home, ".tinyproxyapi", "logs")
	if dir != want {
		t.Errorf("环境变量置空应走真实家目录\n期望: %s\n实际: %s", want, dir)
	}
}

// countLogFiles 统计日志文件本身的份数（当前文件 path 加上 path.N 备份）。
func countLogFiles(t *testing.T, path string) int {
	t.Helper()

	dir := filepath.Dir(path)
	base := filepath.Base(path)
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}

	count := 0
	for _, e := range entries {
		name := e.Name()
		if name == base {
			count++
			continue
		}
		if !strings.HasPrefix(name, base+".") {
			continue
		}
		if _, convErr := strconv.Atoi(name[len(base)+1:]); convErr == nil {
			count++
		}
	}
	return count
}

// TestSetLimitsShrinkingKeepConvergesFileCount 验证 keep 在运行期被调小后，
// 下一次轮转会把磁盘上的日志文件份数收敛到 <= keep（含当前文件），
// 并且当前文件仍可继续写入。
func TestSetLimitsShrinkingKeepConvergesFileCount(t *testing.T) {
	for _, newKeep := range []int{2, 1} {
		dir := t.TempDir()
		path := filepath.Join(dir, "tinyproxyapi.log")
		w, err := New(path, 50, 3)
		if err != nil {
			t.Fatal(err)
		}
		defer w.Close()

		// 写三轮：每轮都触发轮转，最终留下当前文件 + .1 + .2 共 3 份。
		for i := 0; i < 3; i++ {
			if _, err := w.Write([]byte(strings.Repeat("x", 40))); err != nil {
				t.Fatal(err)
			}
		}
		if got := countLogFiles(t, path); got != 3 {
			t.Fatalf("keep=3 时应留下 3 份日志文件，实际 %d", got)
		}

		// 把 keep 调小，下一轮转必须收敛到 <= newKeep。
		w.SetLimits(50, newKeep)
		if _, err := w.Write([]byte(strings.Repeat("y", 40))); err != nil {
			t.Fatal(err)
		}
		if got := countLogFiles(t, path); got > newKeep {
			t.Errorf("keep 调小到 %d 后轮转，磁盘文件数应 <= %d，实际 %d", newKeep, newKeep, got)
		}

		// 当前文件必须仍可继续写入。
		if _, err := w.Write([]byte(strings.Repeat("z", 40))); err != nil {
			t.Fatalf("keep 调小后当前文件应仍可写入: %v", err)
		}
		if got := countLogFiles(t, path); got > newKeep {
			t.Errorf("再次轮转后磁盘文件数应 <= %d，实际 %d", newKeep, got)
		}
	}
}

// TestRotateFailureIsIdentifiable 验证轮转失败**可被识别**，
// 且识别之后仍然满足「数据已落盘、写入器仍可用」。
//
// 可识别性是调用方（main 的 logSink）区分「轮转失败」与「写入失败」的依据：
// 只有写入失败才意味着数据真的丢了，才需要考虑放弃文件日志。
func TestRotateFailureIsIdentifiable(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "tinyproxyapi.log")
	w, err := New(path, 50, 3)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()

	if _, err := w.Write([]byte(strings.Repeat("a", 40))); err != nil {
		t.Fatal(err)
	}

	// Linux 允许改名已打开的文件，用非空目录阻止轮转清理最老的备份。
	if err := os.MkdirAll(filepath.Join(path+".2", "busy"), 0700); err != nil {
		t.Fatal(err)
	}

	n, err := w.Write([]byte(strings.Repeat("b", 40)))
	if err == nil {
		t.Fatal("备份被占用时轮转应返回错误")
	}
	var re *RotateError
	if !errors.As(err, &re) {
		t.Fatalf("轮转失败应能被 errors.As 识别为 *RotateError，实际 %v", err)
	}
	if re == nil || re.Err == nil {
		t.Error("RotateError 应保留底层错误")
	}
	if !strings.Contains(err.Error(), "轮转失败") {
		t.Errorf("错误文案应说明是轮转失败，实际 %q", err.Error())
	}

	// 数据确实已落盘：轮转失败不影响本次写入。
	if n != 40 {
		t.Errorf("轮转失败后仍应把内容追加到当前文件，n = %d, want 40", n)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(data) != 80 {
		t.Errorf("当前文件应为 80 字节（旧 40 + 新 40），实际 %d", len(data))
	}

	// 写入器仍可用：占用解除后轮转与写入恢复正常。
	if err := os.Remove(filepath.Join(path+".2", "busy")); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte(strings.Repeat("c", 40))); err != nil {
		t.Errorf("轮转失败后写入器应仍可用: %v", err)
	}
}

// TestRotateFailureKeepsWriterUsable 验证轮转失败（如备份被占用）后，
// 写入器不会永久失效：当前文件仍能继续追加，错误也不会退化成
// 「日志文件未打开」这种误导性的信息。
func TestRotateFailureKeepsWriterUsable(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "tinyproxyapi.log")
	w, err := New(path, 50, 3)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()

	if _, err := w.Write([]byte(strings.Repeat("a", 40))); err != nil {
		t.Fatal(err)
	}

	// Linux 允许改名已打开的文件，用非空目录阻止轮转清理最老的备份。
	if err := os.MkdirAll(filepath.Join(path+".2", "busy"), 0700); err != nil {
		t.Fatal(err)
	}

	n, err := w.Write([]byte(strings.Repeat("b", 40)))
	if err == nil {
		t.Fatal("备份被占用时轮转应返回错误")
	}
	if strings.Contains(err.Error(), "日志文件未打开") {
		t.Errorf("轮转失败后不应退化为「日志文件未打开」: %v", err)
	}
	if n != 40 {
		t.Errorf("轮转失败后仍应把内容追加到当前文件，n = %d, want 40", n)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(data) != 80 {
		t.Errorf("当前文件应为 80 字节（旧 40 + 新 40），实际 %d", len(data))
	}

	// 占用解除后，轮转与写入应恢复正常。
	if err := os.Remove(filepath.Join(path+".2", "busy")); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte(strings.Repeat("c", 40))); err != nil {
		t.Errorf("占用解除后写入应恢复正常: %v", err)
	}
	if _, err := os.Stat(path + ".1"); err != nil {
		t.Errorf("占用解除后应能正常轮转出 %s.1: %v", path, err)
	}
}
