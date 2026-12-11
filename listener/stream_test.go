package listener

import (
	"context"
	"errors"
	"net"
	"strings"
	"testing"
	"time"
)

// 等会话出现并返回其 ID（有界轮询，不用短 sleep 断言）。
func waitSession(t *testing.T, m *Manager, name string) string {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if ss, ok := m.Get(name); ok && len(ss) > 0 {
			return ss[0].ID
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("3 秒内未出现会话")
	return ""
}

// 流式窗口：200KB 输出能分段读全（摆脱 64KB 预览帽），预览仍只留 64KB。
func TestListenerStreamReadWindow(t *testing.T) {
	m := NewManager()
	if _, err := m.Start("stream1", 18731); err != nil {
		t.Fatal(err)
	}
	defer m.Stop("stream1")
	c, err := net.Dial("tcp", "127.0.0.1:18731")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	payload := strings.Repeat("A", 200*1024)
	if _, err := c.Write([]byte(payload)); err != nil {
		t.Fatal(err)
	}
	id := waitSession(t, m, "stream1")
	// 等流累计到 200KB。
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if n, err := m.StreamLen("stream1", id); err == nil && n >= int64(len(payload)) {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	ctx := context.Background()
	var got []byte
	var offset int64
	for int64(len(got)) < int64(len(payload)) {
		chunk, next, err := m.Read(ctx, "stream1", id, offset, 64*1024, 2*time.Second)
		if err != nil {
			t.Fatalf("分段读失败 offset=%d：%v", offset, err)
		}
		got = append(got, chunk...)
		offset = next
	}
	if string(got) != payload {
		t.Fatalf("分段读内容不符：读到 %d 字节，应为 %d 字节", len(got), len(payload))
	}
	ss, _ := m.Get("stream1")
	if len(ss[0].Preview) != MaxCapturePerSession {
		t.Fatalf("预览应仍只留 %d 字节，实际 %d", MaxCapturePerSession, len(ss[0].Preview))
	}
}

// 流式等待：有数据立即返回，无数据等到超时报 ErrNoNewData，后续数据能续读。
func TestListenerStreamWaitsForData(t *testing.T) {
	m := NewManager()
	if _, err := m.Start("stream2", 18732); err != nil {
		t.Fatal(err)
	}
	defer m.Stop("stream2")
	c, err := net.Dial("tcp", "127.0.0.1:18732")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	id := waitSession(t, m, "stream2")
	ctx := context.Background()
	if _, err := c.Write([]byte("hello\n")); err != nil {
		t.Fatal(err)
	}
	data, next, err := m.Read(ctx, "stream2", id, 0, 64*1024, 2*time.Second)
	if err != nil || string(data) != "hello\n" {
		t.Fatalf("首段应为 hello，实际 %q err=%v", data, err)
	}
	start := time.Now()
	_, _, err = m.Read(ctx, "stream2", id, next, 64*1024, 300*time.Millisecond)
	if !errors.Is(err, ErrNoNewData) {
		t.Fatalf("无新数据应报 ErrNoNewData，实际 %v", err)
	}
	if time.Since(start) > time.Second {
		t.Fatalf("超时等待不应超过 1 秒，实际 %v", time.Since(start))
	}
	if _, err := c.Write([]byte("world\n")); err != nil {
		t.Fatal(err)
	}
	data, _, err = m.Read(ctx, "stream2", id, next, 64*1024, 2*time.Second)
	if err != nil || string(data) != "world\n" {
		t.Fatalf("续读应为 world，实际 %q err=%v", data, err)
	}
}

// 会话关闭：已到的数据先读到，再读报 ErrSessionClosed。
func TestListenerStreamClosed(t *testing.T) {
	m := NewManager()
	if _, err := m.Start("stream3", 18733); err != nil {
		t.Fatal(err)
	}
	defer m.Stop("stream3")
	c, err := net.Dial("tcp", "127.0.0.1:18733")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Write([]byte("bye\n")); err != nil {
		t.Fatal(err)
	}
	id := waitSession(t, m, "stream3")
	c.Close()
	ctx := context.Background()
	data, next, err := m.Read(ctx, "stream3", id, 0, 64*1024, 2*time.Second)
	if err != nil || string(data) != "bye\n" {
		t.Fatalf("关闭前数据应可读：%q err=%v", data, err)
	}
	_, _, err = m.Read(ctx, "stream3", id, next, 64*1024, 2*time.Second)
	if !errors.Is(err, ErrSessionClosed) {
		t.Fatalf("读完关闭会话应报 ErrSessionClosed，实际 %v", err)
	}
}
