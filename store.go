package main

import (
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"
)

const maxResults = 500

type Result struct {
	ID      int64     `json:"id"`
	Time    time.Time `json:"time"`
	Place   string    `json:"place"` // 内网 IP，或公网访问者的地区；不保存公网 IP
	Device  string    `json:"device"`
	Note    string    `json:"note"`
	Down    float64   `json:"down"`    // Mbps
	Up      float64   `json:"up"`      // Mbps
	Ping    float64   `json:"ping"`    // 空闲延迟，毫秒
	Jitter  float64   `json:"jitter"`  // 毫秒
	Loaded  float64   `json:"loaded"`  // 满载延迟，毫秒
	Streams int       `json:"streams"` // 并发连接数
}

// Store 把记录放在一个 JSON 文件里，新记录在前。
type Store struct {
	mu   sync.Mutex
	path string
	list []Result
}

func openStore(path string) (*Store, error) {
	s := &Store{path: path, list: []Result{}}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, &s.list); err != nil {
		return nil, err
	}
	// 旧版本的记录里存的是 ip，换成 place，顺便清掉文件里的公网 IP
	var old []struct {
		IP string `json:"ip"`
	}
	if err := json.Unmarshal(b, &old); err != nil {
		return nil, err
	}
	changed := false
	for i, o := range old {
		if o.IP != "" {
			ip, _ := netip.ParseAddr(o.IP)
			s.list[i].Place = place(ip)
			changed = true
		}
	}
	if changed {
		if err := s.save(s.list); err != nil {
			log.Printf("旧记录里的 IP 没能清理：%v", err)
		}
	}
	return s, nil
}

// checkWritable 在启动时试写一次，免得测完速才发现记录存不下来。
func (s *Store) checkWritable() error {
	f, err := os.CreateTemp(filepath.Dir(s.path), ".write-test-*")
	if err != nil {
		return err
	}
	f.Close()
	return os.Remove(f.Name())
}

func (s *Store) List() []Result {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.list)
}

func (s *Store) Add(r Result) (Result, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r.ID = 1
	if len(s.list) > 0 {
		r.ID = s.list[0].ID + 1
	}
	next := append([]Result{r}, s.list...)
	if len(next) > maxResults {
		next = next[:maxResults]
	}
	return r, s.save(next)
}

func (s *Store) Delete(id int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := slices.DeleteFunc(slices.Clone(s.list), func(r Result) bool { return r.ID == id })
	return s.save(next)
}

// save 先写临时文件再改名，断电也不会留下半个文件；写盘成功后才更新内存。
func (s *Store) save(next []Result) error {
	b, err := json.MarshalIndent(next, "", " ")
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, s.path); err != nil {
		return err
	}
	s.list = next
	return nil
}
