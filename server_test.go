package main

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"
)

func testServer(t *testing.T) (*httptest.Server, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "results.json")
	st, err := openStore(path)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(newServer(st, fstest.MapFS{"index.html": {Data: []byte("ok")}}, false))
	t.Cleanup(ts.Close)
	return ts, path
}

func do(t *testing.T, method, url, ctype, body string, hdr ...string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(method, url, strings.NewReader(body))
	if ctype != "" {
		req.Header.Set("Content-Type", ctype)
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b)
}

func TestIsLAN(t *testing.T) {
	for ip, want := range map[string]bool{
		"127.0.0.1": true, "192.168.1.5": true, "10.0.0.8": true, "172.20.1.1": true,
		"100.100.1.1": true, "fe80::1": true, "fd00::1": true,
		"8.8.8.8": false, "172.32.0.1": false, "2001:4860:4860::8888": false,
	} {
		if got := isLAN(netip.MustParseAddr(ip)); got != want {
			t.Errorf("isLAN(%s) = %v", ip, got)
		}
	}
}

func TestPublicBlocked(t *testing.T) {
	ts, _ := testServer(t)
	if c, _ := do(t, "GET", ts.URL+"/", "", "", "X-Forwarded-For", "192.168.1.9, 8.8.8.8"); c != 403 {
		t.Errorf("公网地址应被拒绝，得到 %d", c)
	}
	if c, b := do(t, "GET", ts.URL+"/api/info", "", "", "X-Forwarded-For", "192.168.1.9"); c != 200 || !strings.Contains(b, `"192.168.1.9"`) {
		t.Errorf("反代后的内网地址应放行：%d %s", c, b)
	}
}

func TestClientIP(t *testing.T) {
	own := ""
	addrs, _ := net.InterfaceAddrs()
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil && !n.IP.IsLoopback() {
			own = n.IP.String()
		}
	}
	for _, c := range [][3]string{
		{"127.0.0.1", "8.8.8.8", "8.8.8.8"},
		{own, "8.8.8.8", "8.8.8.8"},             // 反代写的是本机局域网 IP
		{"192.0.2.77", "8.8.8.8", "192.0.2.77"}, // 其他设备伪造的请求头不采信
		{"127.0.0.1", "", "127.0.0.1"},
	} {
		if c[0] == "" {
			continue
		}
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = net.JoinHostPort(c[0], "1234")
		if c[1] != "" {
			r.Header.Set("X-Forwarded-For", c[1])
		}
		if got := clientIP(r).String(); got != c[2] {
			t.Errorf("来自 %s、XFF=%q：得到 %s，应为 %s", c[0], c[1], got, c[2])
		}
	}
}

func TestPlace(t *testing.T) {
	for ip, want := range map[string]string{
		"192.168.0.230": "192.168.0.230", "8.8.8.8": "美国", "1.0.8.1": "广东省 广州市",
		"14.104.0.1": "重庆市", "1.32.193.1": "香港特别行政区", "255.1.1.1": "公网",
		"2001:250:3003::1": "广东省 汕头市", "2001:250:400::9": "北京市",
	} {
		if got := place(netip.MustParseAddr(ip)); got != want {
			t.Errorf("place(%s) = %q，应为 %q", ip, got, want)
		}
	}
}

// 公网 IP 不能出现在测速记录里，旧文件里的也要清掉；访问者自己的 IP 只在 info 里返回给本人。
func TestNoIPLeak(t *testing.T) {
	path := filepath.Join(t.TempDir(), "results.json")
	os.WriteFile(path, []byte(`[{"id":2,"ip":"1.0.8.1","note":"旧"},{"id":1,"ip":"192.168.0.9","note":"内网"}]`), 0o644)
	st, err := openStore(path)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(newServer(st, fstest.MapFS{}, true))
	defer ts.Close()
	pub := []string{"X-Forwarded-For", "14.104.0.1"}
	_, info := do(t, "GET", ts.URL+"/api/info", "", "", pub...)
	_, saved := do(t, "POST", ts.URL+"/api/results", "application/json", `{"down":1}`, pub...)
	_, list := do(t, "GET", ts.URL+"/api/results", "", "", pub...)
	file, _ := os.ReadFile(path)
	for name, s := range map[string]string{"保存": saved, "列表": list, "文件": string(file)} {
		if strings.Contains(s, "1.0.8.1") || strings.Contains(s, "14.104.0.1") {
			t.Errorf("%s 里出现了公网 IP：%s", name, s)
		}
	}
	if !strings.Contains(info, "14.104.0.1") {
		t.Errorf("本人应能看到自己的 IP：%s", info)
	}
	if !strings.Contains(info, "重庆市") || !strings.Contains(list, "广东省 广州市") {
		t.Errorf("没有显示地区：%s %s", info, list)
	}
	if strings.Contains(list, "192.168.0.9") {
		t.Error("外网访问者看到了内网 IP")
	}
	if _, lan := do(t, "GET", ts.URL+"/api/results", "", ""); !strings.Contains(lan, "192.168.0.9") {
		t.Error("局域网内应能看到内网 IP")
	}
}

func TestResults(t *testing.T) {
	ts, path := testServer(t)
	u := ts.URL + "/api/results"
	if c, _ := do(t, "POST", u, "text/plain", `{}`); c != 415 {
		t.Errorf("非 JSON 应拒绝：%d", c)
	}
	if c, _ := do(t, "POST", u, "application/json", `{"down":-1}`); c != 400 {
		t.Errorf("负数应拒绝：%d", c)
	}
	for range 2 {
		if c, b := do(t, "POST", u, "application/json", `{"down":941.2,"up":938,"note":" 书房 ","ip":"1.2.3.4"}`); c != 200 || !strings.Contains(b, `"书房"`) || strings.Contains(b, "1.2.3.4") {
			t.Fatalf("保存：%d %s", c, b)
		}
	}
	if c, _ := do(t, "DELETE", u+"/1", "", ""); c != 204 {
		t.Errorf("删除：%d", c)
	}
	again, err := openStore(path)
	if err != nil || len(again.List()) != 1 || again.List()[0].ID != 2 {
		t.Errorf("重新打开后的记录不对：%v %v", again, err)
	}
}

func TestUploadCount(t *testing.T) {
	ts, _ := testServer(t)
	if c, _ := do(t, "POST", ts.URL+"/api/up?id=nosuchsession", "", "x"); c != 404 {
		t.Errorf("没有会话应 404：%d", c)
	}
	res, err := http.Get(ts.URL + "/api/up/stat?id=abcdefgh")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	sc := bufio.NewScanner(res.Body)
	sc.Scan()
	if c, _ := do(t, "POST", ts.URL+"/api/up?id=abcdefgh", "", strings.Repeat("x", 1234567)); c != 204 {
		t.Fatalf("上传：%d", c)
	}
	for end := time.Now().Add(3 * time.Second); sc.Scan() && time.Now().Before(end); {
		if strings.Contains(sc.Text(), `"b":1234567}`) {
			return
		}
	}
	t.Error("没有回报正确的字节数")
}
