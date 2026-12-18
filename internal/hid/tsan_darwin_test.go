//go:build darwin

package hid

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestRunLoopStopHasNoDataRace 用 ThreadSanitizer 编译 hid_darwin.c 和桩 IOKit 的小程序
// （testdata/tsan_harness.c），反复起停 run loop 线程：stop 和 rl 的跨线程读写必须
// 没有数据竞争。Go 的 -race 看不到 C 代码，所以单独编一个。没有 clang 时跳过。
func TestRunLoopStopHasNoDataRace(t *testing.T) {
	if testing.Short() {
		t.Skip("-short：跳过 ThreadSanitizer 编译")
	}
	clang, err := exec.LookPath("clang")
	if err != nil {
		t.Skip("没有 clang，跳过")
	}
	dir := t.TempDir()
	// 先确认这台机器的 clang 能用 ThreadSanitizer；不能就跳过。之后用例本身编译失败算失败。
	probe := filepath.Join(dir, "probe.c")
	if err := os.WriteFile(probe, []byte("int main(void){return 0;}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(clang, "-fsanitize=thread", probe, "-o", filepath.Join(dir, "probe")).CombinedOutput(); err != nil {
		t.Skipf("clang 不支持 ThreadSanitizer（%v）：%s", err, out)
	}
	bin := filepath.Join(dir, "tsan_harness")
	build := exec.Command(clang, "-g", "-O1", "-fsanitize=thread", "-I.",
		"testdata/tsan_harness.c", "hid_darwin.c",
		"-framework", "IOKit", "-framework", "CoreFoundation", "-o", bin)
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("ThreadSanitizer 用例编译失败（%v）：%s", err, out)
	}
	run := exec.Command(bin, "500")
	run.Env = append(os.Environ(), "TSAN_OPTIONS=halt_on_error=0")
	out, err := run.CombinedOutput()
	if strings.Contains(string(out), "WARNING: ThreadSanitizer") {
		t.Fatalf("run loop 起停有数据竞争：\n%s", out)
	}
	if err != nil || !strings.Contains(string(out), "500 rounds done") {
		t.Fatalf("ThreadSanitizer 用例没跑完（%v）：\n%s", err, out)
	}
}
