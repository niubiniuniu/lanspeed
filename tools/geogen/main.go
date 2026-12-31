// geogen 把 ip2region 的原始数据精简成 geo/geo.bin.gz：
// 国内只留省和市，国外只留国家，去掉运营商，再合并相邻的同地区地址段。
//
// 用法：go run ./tools/geogen ipv4_source.txt ipv6_source.txt
package main

import (
	"bufio"
	"bytes"
	"compress/gzip"
	_ "embed"
	"encoding/binary"
	"fmt"
	"log"
	"net/netip"
	"os"
	"strings"
)

//go:embed countries.txt
var countriesTxt string

const out = "geo/geo.bin.gz"

var (
	countries = map[string]string{}
	names     = []string{""} // 0 号表示未知
	ids       = map[string]uint64{"": 0}
)

func regionID(country, province, city, code string) uint64 {
	name := ""
	switch {
	case country == "中国" && (province == "0" || province == ""):
		name = "中国"
	case country == "中国" && (city == "0" || city == "" || city == province):
		name = province
	case country == "中国":
		name = province + " " + city
	default:
		name = countries[code]
	}
	id, ok := ids[name]
	if !ok {
		id = uint64(len(names))
		ids[name] = id
		names = append(names, name)
	}
	return id
}

// key 把地址变成可比较的整数；IPv6 只看前 64 位，后面是设备自己的部分。
func key(a netip.Addr) uint64 {
	if a.Is4() {
		b := a.As4()
		return uint64(binary.BigEndian.Uint32(b[:]))
	}
	b := a.As16()
	return binary.BigEndian.Uint64(b[:8])
}

type seg struct{ start, id uint64 }

func load(path string) []seg {
	f, err := os.Open(path)
	if err != nil {
		log.Fatal(err)
	}
	defer f.Close()
	var segs []seg
	add := func(start, id uint64) {
		if n := len(segs); n > 0 && segs[n-1].start == start {
			segs[n-1].id = id // 同一个 /64 里有多段时以最后一段为准
			return
		} else if n > 0 && segs[n-1].id == id {
			return
		}
		segs = append(segs, seg{start, id})
	}
	var next uint64
	full := false
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		p := strings.Split(sc.Text(), "|")
		if len(p) != 7 {
			log.Fatalf("%s：看不懂这一行：%s", path, sc.Text())
		}
		start, end := key(netip.MustParseAddr(p[0])), key(netip.MustParseAddr(p[1]))
		if start > next && !full {
			add(next, 0) // 中间缺的地址段记为未知
		}
		add(start, regionID(p[2], p[3], p[4], p[6]))
		next = end + 1
		full = next == 0
	}
	if err := sc.Err(); err != nil {
		log.Fatal(err)
	}
	return segs
}

func main() {
	if len(os.Args) != 3 {
		log.Fatal("用法：go run ./tools/geogen ipv4_source.txt ipv6_source.txt")
	}
	for _, l := range strings.Split(strings.TrimSpace(countriesTxt), "\n") {
		code, name, _ := strings.Cut(l, " ")
		countries[code] = name
	}
	tables := [][]seg{load(os.Args[1]), load(os.Args[2])}

	var b []byte
	b = binary.AppendUvarint(b, uint64(len(names)))
	for _, n := range names {
		b = binary.AppendUvarint(b, uint64(len(n)))
		b = append(b, n...)
	}
	for _, t := range tables {
		b = binary.AppendUvarint(b, uint64(len(t)))
		var prev uint64
		for _, s := range t {
			b = binary.AppendUvarint(b, s.start-prev)
			b = binary.AppendUvarint(b, s.id)
			prev = s.start
		}
	}
	var gz bytes.Buffer
	w, _ := gzip.NewWriterLevel(&gz, gzip.BestCompression)
	w.Write(b)
	w.Close()
	if err := os.WriteFile(out, gz.Bytes(), 0o644); err != nil {
		log.Fatal(err)
	}
	fmt.Printf("%s：%d 个地区，IPv4 %d 段，IPv6 %d 段，%d KB\n", out, len(names)-1, len(tables[0]), len(tables[1]), gz.Len()/1024)
}
