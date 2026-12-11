package listener

import (
	"bufio"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"
)

// waitFor 轮询 cond 直到成立或超时（AGENTS.md：不用短 sleep 断言，用有界轮询）。
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("超时等待：%s", what)
}

func TestListenerAuthTokenOneTime(t *testing.T) {
	m := NewManager()
	l, err := m.StartAuth("auth-test", 18451, "SECRET-TOKEN")
	if err != nil {
		t.Fatalf("StartAuth: %v", err)
	}
	defer func() { _, _ = m.Stop("auth-test") }()
	port := l.Port

	// 错口令：连接被断开，不登记会话。
	wrong, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), 2*time.Second)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	_, _ = fmt.Fprintln(wrong, "WRONG-TOKEN")
	_ = wrong.SetReadDeadline(time.Now().Add(2 * time.Second))
	buf := make([]byte, 16)
	if _, err := wrong.Read(buf); err == nil {
		t.Fatal("错口令连接应被断开（应读到 EOF/错误）")
	}
	_ = wrong.Close()
	time.Sleep(100 * time.Millisecond)
	if sessions, ok := m.Get("auth-test"); ok && len(sessions) != 0 {
		t.Fatalf("错口令不应登记会话，实际 %d 条", len(sessions))
	}

	// 对口令 + 一句数据：登记会话，预览含数据（不含口令行）。
	good, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), 2*time.Second)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer good.Close()
	_, _ = fmt.Fprintln(good, "SECRET-TOKEN")
	_, _ = fmt.Fprintln(good, "HELLO")
	waitFor(t, "会话登记且预览含 HELLO", func() bool {
		sessions, ok := m.Get("auth-test")
		return ok && len(sessions) == 1 && strings.Contains(sessions[0].Preview, "HELLO")
	})
	sessions, _ := m.Get("auth-test")
	if strings.Contains(sessions[0].Preview, "SECRET-TOKEN") {
		t.Fatal("口令行不应进入预览")
	}

	// 口令一次一用：第二次用同一口令应被拒绝。
	again, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), 2*time.Second)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer again.Close()
	_, _ = fmt.Fprintln(again, "SECRET-TOKEN")
	_ = again.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := again.Read(buf); err == nil {
		t.Fatal("已用过的口令应被拒绝")
	}
	waitFor(t, "会话数仍为 1", func() bool {
		s, _ := m.Get("auth-test")
		return len(s) == 1
	})

	// 发新口令后，新口令可用（每次回连发一个新口令的模型）。
	if err := m.SetAuthToken("auth-test", "SECOND-TOKEN"); err != nil {
		t.Fatalf("SetAuthToken: %v", err)
	}
	second, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), 2*time.Second)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer second.Close()
	_, _ = fmt.Fprintln(second, "SECOND-TOKEN")
	_, _ = fmt.Fprintln(second, "WORLD")
	waitFor(t, "会话数变为 2", func() bool {
		s, _ := m.Get("auth-test")
		return len(s) == 2
	})
}

func TestListenerSend(t *testing.T) {
	m := NewManager()
	l, err := m.Start("send-test", 18452)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _, _ = m.Stop("send-test") }()

	conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", l.Port), 2*time.Second)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close()
	_, _ = fmt.Fprintln(conn, "PING")
	waitFor(t, "会话登记", func() bool {
		s, ok := m.Get("send-test")
		return ok && len(s) == 1
	})
	sessions, _ := m.Get("send-test")
	sid := sessions[0].ID

	// 服务端写回数据，客户端应能读到。
	if err := m.Send("send-test", sid, []byte("PONG\n")); err != nil {
		t.Fatalf("Send: %v", err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	line, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil {
		t.Fatalf("读回包：%v", err)
	}
	if strings.TrimSpace(line) != "PONG" {
		t.Fatalf("回包 = %q，想要 PONG", line)
	}

	// 不存在的会话 / 监听器应报错。
	if err := m.Send("send-test", "no-such-id", []byte("x")); err == nil {
		t.Fatal("不存在的会话应报错")
	}
	if err := m.Send("no-listener", sid, []byte("x")); err == nil {
		t.Fatal("不存在的监听器应报错")
	}
}
