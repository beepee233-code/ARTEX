// Package listener implements TCP callback receivers (回连接收器) for red team
// operations: catch reverse-shell callbacks and OOB connections while the agent
// does other work, and record every session as evidence.
//
// 设计边界（刻意不做）：
//   - 不做交互式 shell 管理器（那是 C2 框架的事，Sliver/Mythic 是集成对象不是
//     竞争对象）。监听器负责「接住连接 + 留证据」；交互式操作由 agent 用 Bash
//     里的 nc/socat 自行完成。
//   - 捕获有上限：快照预览每会话 64KB；流式保留窗口每会话 1MB（见
//     MaxStreamPerSession），防止目标把监听器当数据泵灌爆内存。
//   - 端口白名单默认 1024-65535（绑低端口需要 root，服务用户没有；真要 80/443
//     走 hostd 或端口转发）。
//
// 流式读取（二开 gap-5）：每个会话除 64KB 预览外还保留最近 1MB 输出流
// （streamBuf，滑窗 + 偏移量），Manager.Read 按偏移分段阻塞读取，
// session 层据此做“发命令 → 流式读到静默”的真交互。不再有 64KB 截断。
//
// PTY 边界（诚实说明）：PTY 分配是目标侧 shell 进程的属性，监听器作为
// TCP 端点无法替目标分配 PTY；要真终端请在目标上执行
// python3 -c 'import pty;pty.spawn("/bin/bash")' 或 script -qc /bin/bash，
// 流式读写让这类交互现在能正常工作。
//
// 二开 slice 2 例外（内网反弹会话需要）：
//   - Send 提供最小交互写（单次写入，不做终端模拟/多路复用），仅供内网
//     reverse_shell 驱动调用；
//   - StartAuth 提供一次性回连口令（首行校验、一次一用、失败不登记），
//     未设口令时保持旧行为。
//
// 并发模型：每个 listener 一个 accept goroutine + 每连接一个读 goroutine；
// Manager.mu 保护 listeners map。Stop 优雅关闭（关 accept、关全部连接）。
package listener

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	// MaxCapturePerSession 是单个会话捕获的字节上限（防灌爆）。
	MaxCapturePerSession = 64 * 1024
	// MaxStreamPerSession 是单个会话流式保留窗口（最近 1MB 输出）。
	// 2000 会话理论上限 2GB——实际只有真实收到数据的会话才占内存；
	// 操作员监听器上通常只有个位数会话。窗口滑出时 Read 按现存最老
	// 字节返回，调用方以 nextOffset 跳变感知缺口。
	MaxStreamPerSession = 1024 * 1024
	// MaxReadChunk 是单次 Read 最多返回的字节数。
	MaxReadChunk = 256 * 1024
	// MaxSessionsPerListener 是每个监听器保留的会话上限。监听器按设计对公网开放，
	// 不限量的话一个扫描器就能把会话列表和 goroutine 堆到内存耗尽。
	MaxSessionsPerListener = 2000
	// MinPort/MaxPort 是允许绑定的端口范围。
	MinPort = 1024
	MaxPort = 65535
)

// ErrNoNewData 表示等待超时仍无新数据（调用方据此判定“静默”）。
var ErrNoNewData = errors.New("等待超时，无新数据")

// ErrSessionClosed 表示会话已关闭且无未读数据。
var ErrSessionClosed = errors.New("会话已关闭")

// streamBuf 是一个会话的输出流：保留最近 MaxStreamPerSession 字节
// （滑窗），total 是自会话建立累计写入的字节数（单调递增的偏移量），
// Read 按偏移阻塞等待新数据。cond 只在 append/close 时 Broadcast。
type streamBuf struct {
	mu     sync.Mutex
	cond   *sync.Cond
	data   []byte // 保留窗口：最近的输出，长度 <= MaxStreamPerSession
	total  int64  // 累计写入字节数
	closed bool
}

func newStreamBuf() *streamBuf {
	b := &streamBuf{}
	b.cond = sync.NewCond(&b.mu)
	return b
}

func (b *streamBuf) append(p []byte) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.total += int64(len(p))
	b.data = append(b.data, p...)
	if len(b.data) > MaxStreamPerSession {
		// 滑窗：只留最后 MaxStreamPerSession 字节。
		b.data = append([]byte(nil), b.data[len(b.data)-MaxStreamPerSession:]...)
	}
	b.cond.Broadcast()
}

func (b *streamBuf) close() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.closed = true
	b.cond.Broadcast()
}

// trySlice 在已持有锁时取 [offset, offset+maxBytes) 的数据；
// 无新数据返回 ok=false。offset 早于保留窗口时从现存最老字节开始
// （调用方以 nextOffset 跳变感知缺口）。
func (b *streamBuf) trySlice(offset int64, maxBytes int) ([]byte, int64, bool) {
	windowStart := b.total - int64(len(b.data))
	if offset >= b.total {
		return nil, offset, false
	}
	start := offset
	if start < windowStart {
		start = windowStart
	}
	i := start - windowStart
	avail := b.data[i:]
	n := len(avail)
	if n > maxBytes {
		n = maxBytes
	}
	out := make([]byte, n)
	copy(out, avail[:n])
	return out, start + int64(n), true
}

// readAt 阻塞等待 offset 之后的数据：有数据立即返回；会话关闭返回
// ErrSessionClosed；超时无新数据返回 ErrNoNewData；ctx 取消返回 ctx.Err()。
func (b *streamBuf) readAt(ctx context.Context, offset int64, maxBytes int, timeout time.Duration) ([]byte, int64, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if data, next, ok := b.trySlice(offset, maxBytes); ok {
		return data, next, nil
	}
	if b.closed {
		return nil, offset, ErrSessionClosed
	}
	deadline := time.Now().Add(timeout)
	broadcast := func() {
		b.mu.Lock()
		b.cond.Broadcast()
		b.mu.Unlock()
	}
	timer := time.AfterFunc(timeout, broadcast)
	defer timer.Stop()
	done := make(chan struct{})
	defer close(done)
	if ctx != nil {
		go func() {
			select {
			case <-ctx.Done():
				broadcast()
			case <-done:
			}
		}()
	}
	for {
		b.cond.Wait()
		if data, next, ok := b.trySlice(offset, maxBytes); ok {
			return data, next, nil
		}
		if b.closed {
			return nil, offset, ErrSessionClosed
		}
		if ctx != nil {
			select {
			case <-ctx.Done():
				return nil, offset, ctx.Err()
			default:
			}
		}
		if time.Now().After(deadline) {
			return nil, offset, ErrNoNewData
		}
	}
}

// Session 是一次回连的记录。
type Session struct {
	ID          string    `json:"id"`
	Remote      string    `json:"remote"`
	ConnectedAt time.Time `json:"connected_at"`
	LastActive  time.Time `json:"last_active"`
	BytesIn     int64     `json:"bytes_in"`
	// Preview 是捕获的前 MaxCapturePerSession 字节（UTF-8 容错解码）。
	// 反弹 shell 的初始输出、OOB 请求行、banner 都在这里。
	Preview string `json:"preview"`
	Open    bool   `json:"open"`

	conn net.Conn // 会话超限被淘汰时用它断开，让读 goroutine 自然退出
	// stream 是该会话的输出流（保留最近 1MB，见 streamBuf）；
	// Preview 只留前 64KB 供快照展示，完整输出走 Manager.Read。
	stream *streamBuf
}

// Listener 是一个运行中的回连接收器。
type Listener struct {
	Name      string     `json:"name"`
	Port      int        `json:"port"`
	StartedAt time.Time  `json:"started_at"`
	Sessions  []*Session `json:"sessions"`

	mu   sync.Mutex
	ln   net.Listener
	ctx  context.Context
	stop context.CancelFunc
	// authToken 是一次性回连口令（二开 slice 2）：authRequired 时每个新连接
	// 首行必须发对当前口令，否则直接断开且不登记会话；校验成功后立即清零，
	// 同一口令只能用一次；口令耗尽后未发新口令前的新连接一律拒绝。
	authToken string
	// authRequired 表示该监听器要求回连口令（StartAuth 设过非空口令即为真）。
	authRequired bool
}

// appendSession 记录新连接；会话数达到上限时先淘汰最老的已关闭会话，
// 若全都还开着则淘汰最老的一条并断开它，保证会话列表有界。
func (l *Listener) appendSession(s *Session) {
	var evicted *Session
	l.mu.Lock()
	if len(l.Sessions) >= MaxSessionsPerListener {
		drop := 0
		for i := range l.Sessions {
			if !l.Sessions[i].Open {
				drop = i
				break
			}
		}
		evicted = l.Sessions[drop]
		l.Sessions = append(l.Sessions[:drop], l.Sessions[drop+1:]...)
	}
	l.Sessions = append(l.Sessions, s)
	l.mu.Unlock()
	if evicted != nil && evicted.conn != nil {
		_ = evicted.conn.Close()
	}
}

// Snapshot 返回会话列表的拷贝（按连接时间倒序，最新的在前）。
func (l *Listener) Snapshot() []Session {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]Session, 0, len(l.Sessions))
	for i := len(l.Sessions) - 1; i >= 0; i-- {
		out = append(out, *l.Sessions[i])
	}
	return out
}

// Manager 管理全部监听器（进程级单例，由 server 持有）。
type Manager struct {
	mu        sync.Mutex
	listeners map[string]*Listener
}

// NewManager 构造。
func NewManager() *Manager {
	return &Manager{listeners: map[string]*Listener{}}
}

// validateName 校验监听器名（防路径类注入，只是个键）。
func validateName(name string) error {
	if name == "" || len(name) > 64 {
		return fmt.Errorf("名称须为 1-64 字符")
	}
	for _, r := range name {
		ok := r == '-' || r == '_' || r == '.' ||
			(r >= '0' && r <= '9') || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z')
		if !ok {
			return fmt.Errorf("名称只允许字母数字与 -_.")
		}
	}
	return nil
}

// Start 起一个监听器。端口必须在 MinPort-MaxPort；同名已存在则报错。
func (m *Manager) Start(name string, port int) (*Listener, error) {
	if err := validateName(name); err != nil {
		return nil, err
	}
	if port < MinPort || port > MaxPort {
		return nil, fmt.Errorf("端口须在 %d-%d（低端口需要特权，走端口转发）", MinPort, MaxPort)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.listeners[name]; ok {
		return nil, fmt.Errorf("监听器 %q 已存在", name)
	}
	// 不同监听器抢同一端口在 net.Listen 处自然失败，无需额外查重。
	ln, err := net.Listen("tcp", fmt.Sprintf(":%d", port))
	if err != nil {
		return nil, fmt.Errorf("绑定 :%d 失败: %w", port, err)
	}
	ctx, stop := context.WithCancel(context.Background())
	l := &Listener{Name: name, Port: port, StartedAt: time.Now(), ln: ln, ctx: ctx, stop: stop}
	m.listeners[name] = l
	go l.acceptLoop()
	return l, nil
}

// StartAuth 起一个带一次性回连口令的监听器（见 Listener.authToken）。
// 口令为空时等价于 Start（无校验，兼容旧行为）；非空时此后每个回连
// 都必须先对上一个未用口令。
func (m *Manager) StartAuth(name string, port int, token string) (*Listener, error) {
	l, err := m.Start(name, port)
	if err != nil {
		return nil, err
	}
	if token != "" {
		l.mu.Lock()
		l.authToken = token
		l.authRequired = true
		l.mu.Unlock()
	}
	return l, nil
}

// SetAuthToken 给已存在的监听器发一个新的回连口令（一次一用；
// 空口令表示取消口令要求，回到 Start 的旧行为）。
// 每次预期回连前由调用方发一个新口令并把它写进投递的载荷里。
func (m *Manager) SetAuthToken(name, token string) error {
	m.mu.Lock()
	l, ok := m.listeners[name]
	m.mu.Unlock()
	if !ok {
		return fmt.Errorf("监听器 %q 不存在", name)
	}
	l.mu.Lock()
	l.authToken = token
	l.authRequired = token != ""
	l.mu.Unlock()
	return nil
}

// RandomToken 生成一个 16 字节随机 hex 口令（一次性回连口令用）。
func RandomToken() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("fallback-%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}

// Send 向指定监听器的指定会话写数据（回连 shell 的交互写入口，
// 二开 slice 2）。会话不存在/已关闭时返回错误。
func (m *Manager) Send(listenerName, sessionID string, data []byte) error {
	m.mu.Lock()
	l, ok := m.listeners[listenerName]
	m.mu.Unlock()
	if !ok {
		return fmt.Errorf("监听器 %q 不存在", listenerName)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, s := range l.Sessions {
		if s.ID == sessionID {
			if !s.Open || s.conn == nil {
				return fmt.Errorf("会话 %s 已关闭", sessionID)
			}
			_ = s.conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
			if _, err := s.conn.Write(data); err != nil {
				return fmt.Errorf("向会话 %s 写数据失败：%w", sessionID, err)
			}
			return nil
		}
	}
	return fmt.Errorf("会话 %s 不存在", sessionID)
}

// acceptLoop 接受回连，每个连接一个读 goroutine。
func (l *Listener) acceptLoop() {
	for {
		conn, err := l.ln.Accept()
		if err != nil {
			return // 监听器已关闭
		}
		if l.ctx.Err() != nil {
			_ = conn.Close()
			return
		}
		go l.handleConn(conn)
	}
}

// handleConn 捕获一个会话：远端地址、时间、有界预览。连接保持打开（回连的
// shell/banner 通常保持连接），远端关闭或监听器停止时收尾。
// 要求口令时，先读首行校验（10 秒超时），失败直接断开不登记；
// 成功则清零口令（一次一用），且首行口令不进预览；口令耗尽后未发新口令
// 前的新连接一律拒绝（不回落到无校验）。
func (l *Listener) handleConn(conn net.Conn) {
	br := bufio.NewReader(conn)
	l.mu.Lock()
	token := l.authToken
	required := l.authRequired
	l.mu.Unlock()
	if required {
		_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
		line, err := br.ReadString('\n')
		if err != nil {
			_ = conn.Close()
			return
		}
		if token == "" || subtle.ConstantTimeCompare([]byte(strings.TrimSpace(line)), []byte(token)) != 1 {
			_ = conn.Close()
			return
		}
		l.mu.Lock()
		l.authToken = ""
		l.mu.Unlock()
	}
	s := &Session{
		ID:          fmt.Sprintf("%d", time.Now().UnixNano()),
		Remote:      conn.RemoteAddr().String(),
		ConnectedAt: time.Now(),
		Open:        true,
		conn:        conn,
		stream:      newStreamBuf(),
	}
	l.appendSession(s)
	defer func() {
		// 字段写入必须与 Snapshot 的读取同锁，否则悬空读（-race 会报）。
		l.mu.Lock()
		s.Open = false
		l.mu.Unlock()
		s.stream.close()
		_ = conn.Close()
	}()
	buf := make([]byte, 4096)
	var captured int
	for {
		if l.ctx.Err() != nil {
			return
		}
		_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
		n, err := br.Read(buf)
		if n > 0 {
			l.mu.Lock()
			s.LastActive = time.Now()
			s.BytesIn += int64(n)
			if captured < MaxCapturePerSession {
				take := n
				if captured+take > MaxCapturePerSession {
					take = MaxCapturePerSession - captured
				}
				s.Preview += string(buf[:take])
				// 丢弃非可打印垃圾的粗处理交给序列化端（JSON 会转义），这里不洗。
				captured += take
			}
			l.mu.Unlock()
			s.stream.append(buf[:n])
		}
		if err != nil {
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				continue // 读超时不是关闭：回连 shell 可能长时间静默
			}
			return // 远端关闭
		}
	}
}

// findSession 找指定会话（返回内部指针，调用方不得跨锁长期持有）。
func (m *Manager) findSession(listenerName, sessionID string) (*Session, error) {
	m.mu.Lock()
	l, ok := m.listeners[listenerName]
	m.mu.Unlock()
	if !ok {
		return nil, fmt.Errorf("监听器 %q 不存在", listenerName)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, s := range l.Sessions {
		if s.ID == sessionID {
			return s, nil
		}
	}
	return nil, fmt.Errorf("会话 %s 不存在", sessionID)
}

// Read 按偏移阻塞读取会话输出流：offset 之后有数据立即返回最多
// maxBytes（超过 MaxReadChunk 时按 MaxReadChunk）；无新数据时等到 timeout
// 返回 ErrNoNewData；会话已关闭且无未读数据返回 ErrSessionClosed；
// ctx 取消返回 ctx.Err()。返回的 nextOffset 供下一次 Read 续读。
func (m *Manager) Read(ctx context.Context, listenerName, sessionID string, offset int64, maxBytes int, timeout time.Duration) ([]byte, int64, error) {
	if maxBytes <= 0 || maxBytes > MaxReadChunk {
		maxBytes = MaxReadChunk
	}
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	s, err := m.findSession(listenerName, sessionID)
	if err != nil {
		return nil, 0, err
	}
	if s.stream == nil {
		return nil, 0, fmt.Errorf("会话 %s 无输出流", sessionID)
	}
	return s.stream.readAt(ctx, offset, maxBytes, timeout)
}

// StreamLen 返回会话累计收到的输出字节数（Read 的偏移量基准）。
func (m *Manager) StreamLen(listenerName, sessionID string) (int64, error) {
	s, err := m.findSession(listenerName, sessionID)
	if err != nil {
		return 0, err
	}
	if s.stream == nil {
		return 0, fmt.Errorf("会话 %s 无输出流", sessionID)
	}
	s.stream.mu.Lock()
	defer s.stream.mu.Unlock()
	return s.stream.total, nil
}

// Stop 停一个监听器并返回它的最终会话快照。
func (m *Manager) Stop(name string) ([]Session, error) {
	m.mu.Lock()
	l, ok := m.listeners[name]
	if !ok {
		m.mu.Unlock()
		return nil, fmt.Errorf("监听器 %q 不存在", name)
	}
	delete(m.listeners, name)
	m.mu.Unlock()
	l.stop()
	_ = l.ln.Close()
	// 给读 goroutine 一点时间收尾标记 Open=false。
	time.Sleep(200 * time.Millisecond)
	return l.Snapshot(), nil
}

// Get 返回一个监听器的会话快照。
func (m *Manager) Get(name string) ([]Session, bool) {
	m.mu.Lock()
	l, ok := m.listeners[name]
	m.mu.Unlock()
	if !ok {
		return nil, false
	}
	return l.Snapshot(), true
}

// List 返回全部运行中的监听器（按名字排序）。
func (m *Manager) List() []*Listener {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]*Listener, 0, len(m.listeners))
	for _, l := range m.listeners {
		out = append(out, l)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}
