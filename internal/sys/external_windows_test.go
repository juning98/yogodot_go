package sys

import (
	"context"
	"crypto/rand"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"
)

func TestCheckProtocolRejectsInvalidLinks(t *testing.T) {
	for _, link := range []string{"", "relative/url", "C://file.exe", "cmd.exe", "https:invalid", "codex://x\narg", "claude://x\x00", "http://a/\""} {
		if err := checkProtocol(link); err == nil || !strings.Contains(err.Error(), "无效") {
			t.Errorf("checkProtocol(%q) = %v", link, err)
		}
	}
	unknown := "yogodtest" + strings.ToLower(rand.Text()) + "://threads/test"
	if err := checkProtocol(unknown); err == nil || !strings.Contains(err.Error(), "未注册") {
		t.Errorf("missing protocol handler: %v", err)
	}
}

// TestLiveExternalLink 需交互式 Windows 桌面，显式启用后临时注册随机的测试协议。
// 启动器加入单独的 Job，测试进程负责关闭它。绝不把 go test 自身放进 Job。
func TestLiveExternalLink(t *testing.T) {
	const run = "-test.run=^TestLiveExternalLink$"
	if args := os.Args; len(args) >= 5 && args[1] == run && args[2] == "--" {
		switch args[3] {
		case "launcher":
			// 父进程先关联 Job，随后才通过管道发送链接。
			var link string
			if _, err := fmt.Fscanln(os.Stdin, &link); err != nil {
				t.Fatal(err)
			}
			var err error
			if args[4] == "app" {
				err = LaunchApp(App{Launch: link})
			} else {
				err = OpenBrowser(link)
			}
			if err != nil {
				t.Fatal(err)
			}
		case "receiver":
			if len(args) != 6 {
				t.Fatal("expected exactly one URI")
			}
			dir := args[4]
			payload := fmt.Sprintf("%d %d %s", os.Getpid(), os.Getppid(), args[5])
			if err := os.WriteFile(filepath.Join(dir, "received"), []byte(payload), 0600); err != nil {
				t.Fatal(err)
			}
			for end := time.Now().Add(15 * time.Second); time.Now().Before(end); {
				if _, err := os.Stat(filepath.Join(dir, "done")); err == nil {
					return
				}
				time.Sleep(25 * time.Millisecond)
			}
		}
		return
	}
	if os.Getenv("YOGOD_TEST_DESKTOP") != "1" {
		t.Skip("set YOGOD_TEST_DESKTOP=1 on a Windows desktop")
	}
	for _, tc := range []struct{ name, suffix string }{
		{"app", "://"},
		{"claude", "://code/continue?session=one%2Ftwo%26three&test=1"},
		{"codex", "://threads/t%2F1%3Fx%23%E7%89%87"},
	} {
		t.Run(tc.name, func(t *testing.T) { testDesktopLink(t, run, tc.name, tc.suffix) })
	}
}

func testDesktopLink(t *testing.T, run, kind, suffix string) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	scheme := "yogodtest" + strings.ToLower(rand.Text())
	key := `HKCU\Software\Classes\` + scheme
	reg := func(args ...string) {
		t.Helper()
		cmd := exec.Command("reg.exe", args...)
		cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("reg: %v %s", err, out)
		}
	}
	reg("add", key, "/ve", "/d", "URL:yogod test")
	defer reg("delete", key, "/f")
	reg("add", key, "/v", "URL Protocol", "/d", "")
	reg("add", key+`\shell\open\command`, "/ve", "/d",
		fmt.Sprintf(`"%s" %s -- receiver "%s" "%%1"`, exe, run, dir))

	job, err := NewJob()
	if err != nil {
		t.Fatal(err)
	}
	defer job.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, run, "--", "launcher", kind)
	var output strings.Builder
	cmd.Stdout, cmd.Stderr = &output, &output
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	if err = job.AssignPID(cmd.Process); err != nil {
		in.Close()
		cmd.Wait()
		t.Fatal(err)
	}
	link := scheme + suffix
	_, err = fmt.Fprintln(in, link)
	in.Close()
	if waitErr := cmd.Wait(); waitErr != nil || err != nil {
		t.Fatalf("launcher: %v %v %s", waitErr, err, output.String())
	}
	var result []string
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); {
		b, err := os.ReadFile(filepath.Join(dir, "received"))
		if err == nil && len(b) > 0 {
			result = strings.Fields(string(b))
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if len(result) != 3 {
		t.Fatalf("wrong URI: %q", result)
	}
	id, err := strconv.Atoi(result[0])
	if err != nil {
		t.Fatal(err)
	}
	receiver, err := syscall.OpenProcess(syscall.SYNCHRONIZE|processQueryLimitedInformation, false, uint32(id))
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.CloseHandle(receiver)
	defer func() {
		if err := os.WriteFile(filepath.Join(dir, "done"), nil, 0600); err != nil {
			t.Error(err)
		}
		if status, err := syscall.WaitForSingleObject(receiver, 3000); err != nil || status != syscall.WAIT_OBJECT_0 {
			t.Errorf("receiver did not exit: wait=%d err=%v", status, err)
		}
	}()
	// Explorer 可能把空地址 scheme:// 规范化为 scheme:///。带会话的路径和查询串必须完全一致。
	if result[2] != link && !(suffix == "://" && result[2] == link+"/") {
		t.Errorf("wrong URI: got %q want %q", result[2], link)
	}
	var member int32
	ok, _, e := modk32.NewProc("IsProcessInJob").Call(uintptr(receiver), uintptr(job.handle), uintptr(unsafe.Pointer(&member)))
	if ok == 0 {
		t.Fatal(e)
	}
	job.Close()
	status, err := syscall.WaitForSingleObject(receiver, 400)
	t.Logf("launcher=%d receiver=%d parent=%s inJob=%t aliveAfterClose=%t", cmd.Process.Pid, id, result[1], member != 0, status == syscall.WAIT_TIMEOUT)
	if result[1] == strconv.Itoa(cmd.Process.Pid) || member != 0 || err != nil || status != syscall.WAIT_TIMEOUT {
		t.Fatalf("external app coupled to launcher (wait=%d err=%v)", status, err)
	}
}
