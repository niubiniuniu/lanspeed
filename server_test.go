package main

import (
	"bufio"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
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
