package main

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"log"
	"math"
	"net/http"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	maxStream    = 60 * time.Second // 单条测速流最长时间
	stallTimeout = 10 * time.Second // 对方不收数据多久算断开
	maxSessions  = 64
)

type server struct {
	store   *Store
	host    string
	payload []byte // 随机数据，避免中途被压缩

	mu       sync.Mutex
	sessions map[string]*atomic.Int64 // 上传会话 -> 已收到的字节数
	active   map[string]int           // 正在测速的 IP -> 流数量
}

func newServer(store *Store, static fs.FS, allowPublic bool) http.Handler {
	s := &server{
		store:    store,
		payload:  make([]byte, 1<<20),
		sessions: map[string]*atomic.Int64{},
		active:   map[string]int{},
	}
	s.host, _ = os.Hostname()
	rand.Read(s.payload)

	mux := http.NewServeMux()
	mux.Handle("GET /", http.FileServerFS(static))
	mux.HandleFunc("GET /api/info", s.info)
	mux.HandleFunc("GET /api/ping", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) })
	mux.HandleFunc("GET /api/down", s.down)
	mux.HandleFunc("GET /api/up/stat", s.upStat)
	mux.HandleFunc("POST /api/up", s.up)
	mux.HandleFunc("GET /api/results", s.listResults)
	mux.HandleFunc("POST /api/results", s.addResult)
	mux.HandleFunc("DELETE /api/results/{id}", s.deleteResult)

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !allowPublic && !isLAN(clientIP(r)) {
			http.Error(w, "只允许局域网访问", http.StatusForbidden)
			return
		}
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		if strings.HasPrefix(r.URL.Path, "/api/") {
			h.Set("Cache-Control", "no-store, no-transform")
		} else {
			h.Set("Cache-Control", "no-cache")
		}
		mux.ServeHTTP(w, r)
	})
}

// track 登记一条测速流，返回注销函数。
func (s *server) track(r *http.Request) func() {
	ip := clientIP(r).String()
	s.mu.Lock()
	s.active[ip]++
	s.mu.Unlock()
	return func() {
		s.mu.Lock()
		if s.active[ip]--; s.active[ip] <= 0 {
			delete(s.active, ip)
		}
		s.mu.Unlock()
	}
}

func (s *server) info(w http.ResponseWriter, r *http.Request) {
	ip := clientIP(r).String()
	s.mu.Lock()
	others := len(s.active)
	if s.active[ip] > 0 {
		others--
	}
	s.mu.Unlock()
	writeJSON(w, map[string]any{
		"host": s.host, "ip": ip, "place": place(clientIP(r)), // ip 只发给访问者本人
		"others": others, "version": version,
		"local": clientIP(r).IsLoopback(), "lan": isLAN(clientIP(r)),
	})
}

// down 持续发送随机数据，直到浏览器断开。
func (s *server) down(w http.ResponseWriter, r *http.Request) {
	defer s.track(r)()
	w.Header().Set("Content-Type", "application/octet-stream")
	rc := http.NewResponseController(w)
	limit := maxStream
	// 浏览器会说明要测多久，到点就停，免得断开的消息没传到时还在白发
	if sec, err := strconv.Atoi(r.URL.Query().Get("sec")); err == nil && sec > 0 && time.Duration(sec)*time.Second < limit {
		limit = time.Duration(sec) * time.Second
	}
	for end := time.Now().Add(limit); time.Now().Before(end); {
		rc.SetWriteDeadline(time.Now().Add(stallTimeout))
		if _, err := w.Write(s.payload); err != nil {
			return
		}
	}
	rc.SetWriteDeadline(time.Time{})
}

// upStat 开启一个上传会话，并每 100 毫秒回报服务端真正收到的字节数。
// 浏览器自己看到的上传进度包含发送缓冲区，会偏高，所以以这里为准。
func (s *server) upStat(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	if len(id) < 8 || len(id) > 64 {
		http.Error(w, "会话编号无效", http.StatusBadRequest)
		return
	}
	n := new(atomic.Int64)
	s.mu.Lock()
	_, dup := s.sessions[id]
	full := len(s.sessions) >= maxSessions
	if !dup && !full {
		s.sessions[id] = n
	}
	s.mu.Unlock()
	if dup || full {
		http.Error(w, "暂时无法开始上传测试", http.StatusServiceUnavailable)
		return
	}
	defer func() {
		s.mu.Lock()
		delete(s.sessions, id)
		s.mu.Unlock()
	}()
	defer s.track(r)()

	w.Header().Set("Content-Type", "text/event-stream") // 反代看到这个类型会立即转发
	rc := http.NewResponseController(w)
	start := time.Now()
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for time.Since(start) < maxStream {
		rc.SetWriteDeadline(time.Now().Add(stallTimeout))
		_, err := fmt.Fprintf(w, "data: {\"t\":%d,\"b\":%d}\n\n", time.Since(start).Milliseconds(), n.Load())
		if err != nil || rc.Flush() != nil {
			return
		}
		select {
		case <-tick.C:
		case <-r.Context().Done():
			return
		}
	}
	rc.SetWriteDeadline(time.Time{})
}

var bufPool = sync.Pool{New: func() any { b := make([]byte, 256<<10); return &b }}

// up 接收并丢弃上传数据，只计数。
func (s *server) up(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	n := s.sessions[r.URL.Query().Get("id")]
	s.mu.Unlock()
	if n == nil {
		w.Header().Set("Connection", "close")
		http.Error(w, "上传会话不存在", http.StatusNotFound)
		return
	}
	defer s.track(r)()
	rc := http.NewResponseController(w)
	buf := bufPool.Get().(*[]byte)
	defer bufPool.Put(buf)
	for end := time.Now().Add(maxStream); time.Now().Before(end); {
		rc.SetReadDeadline(time.Now().Add(stallTimeout))
		k, err := r.Body.Read(*buf)
		n.Add(int64(k))
		if err == io.EOF {
			rc.SetReadDeadline(time.Time{})
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if err != nil {
			return
		}
	}
}

func (s *server) listResults(w http.ResponseWriter, r *http.Request) {
	list := s.store.List()
	if !isLAN(clientIP(r)) { // 外网访问者不需要知道内网有哪些 IP
		for i := range list {
			if ip, err := netip.ParseAddr(list[i].Place); err == nil && isPrivate(ip) {
				list[i].Place = "局域网"
			}
		}
	}
	writeJSON(w, list)
}

func (s *server) addResult(w http.ResponseWriter, r *http.Request) {
	// 要求 JSON 类型：其他网站的跨站请求会因此触发预检而被浏览器拦下。
	if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		http.Error(w, "需要 JSON", http.StatusUnsupportedMediaType)
		return
	}
	var in Result
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&in); err != nil {
		http.Error(w, "数据格式不对", http.StatusBadRequest)
		return
	}
	for _, v := range []float64{in.Down, in.Up, in.Ping, in.Jitter, in.Loaded} {
		if v < 0 || v > 1e7 || math.IsNaN(v) {
			http.Error(w, "数值超出范围", http.StatusBadRequest)
			return
		}
	}
	note := []rune(strings.TrimSpace(in.Note))
	if len(note) > 30 {
		note = note[:30]
	}
	in.Note = string(note)
	in.Time = time.Now()
	in.Place = place(clientIP(r))
	in.Device = deviceName(r.UserAgent())
	saved, err := s.store.Add(in)
	if err != nil {
		log.Printf("保存记录失败：%v", err)
		http.Error(w, "保存失败，请检查数据目录的写入权限", http.StatusInternalServerError)
		return
	}
	writeJSON(w, saved)
}

func (s *server) deleteResult(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.Error(w, "编号无效", http.StatusBadRequest)
		return
	}
	if err := s.store.Delete(id); err != nil {
		log.Printf("删除记录失败：%v", err)
		http.Error(w, "删除失败", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// deviceName 从 User-Agent 猜设备类型，顺序有讲究：安卓的 UA 里也有 Linux。
func deviceName(ua string) string {
	for _, p := range [][2]string{
		{"iPhone", "iPhone"}, {"iPad", "iPad"}, {"OpenHarmony", "鸿蒙"}, {"Android", "安卓"},
		{"Windows", "Windows"}, {"Macintosh", "Mac"}, {"CrOS", "ChromeOS"}, {"Linux", "Linux"},
	} {
		if strings.Contains(ua, p[0]) {
			return p[1]
		}
	}
	return "未知设备"
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	json.NewEncoder(w).Encode(v)
}
