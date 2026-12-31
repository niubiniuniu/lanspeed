package main

import (
	"bufio"
	"bytes"
	"compress/gzip"
	_ "embed"
	"encoding/binary"
	"io"
	"log"
	"net/netip"
	"sort"
	"sync"
)

// 离线归属地数据，由 tools/geogen 生成。查询全在本机完成，不会把访问者 IP 发给别人。
//
//go:embed geo/geo.bin.gz
var geoData []byte

type geoTable struct {
	start []uint64
	id    []uint16
}

type geoDB struct {
	names  []string
	v4, v6 geoTable
}

// 第一次遇到公网地址时才解压，只在局域网用就不占内存。
var loadGeo = sync.OnceValue(func() *geoDB {
	db, err := parseGeo(geoData)
	if err != nil {
		log.Printf("归属地数据读取失败，公网访问者只显示“公网”：%v", err)
		return &geoDB{}
	}
	return db
})

func parseGeo(data []byte) (*geoDB, error) {
	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	r := bufio.NewReader(gz)
	n, err := binary.ReadUvarint(r)
	if err != nil {
		return nil, err
	}
	db := &geoDB{names: make([]string, n)}
	for i := range db.names {
		l, err := binary.ReadUvarint(r)
		if err != nil {
			return nil, err
		}
		b := make([]byte, l)
		if _, err := io.ReadFull(r, b); err != nil {
			return nil, err
		}
		db.names[i] = string(b)
	}
	for _, t := range []*geoTable{&db.v4, &db.v6} {
		n, err := binary.ReadUvarint(r)
		if err != nil {
			return nil, err
		}
		t.start, t.id = make([]uint64, n), make([]uint16, n)
		var at uint64
		for i := range t.start {
			d, err := binary.ReadUvarint(r)
			if err != nil {
				return nil, err
			}
			id, err := binary.ReadUvarint(r)
			if err != nil {
				return nil, err
			}
			at += d
			t.start[i], t.id[i] = at, uint16(id)
		}
	}
	return db, nil
}

func (db *geoDB) lookup(ip netip.Addr) string {
	t, k := &db.v6, uint64(0)
	if ip.Is4() {
		b := ip.As4()
		t, k = &db.v4, uint64(binary.BigEndian.Uint32(b[:]))
	} else {
		b := ip.As16()
		k = binary.BigEndian.Uint64(b[:8])
	}
	i := sort.Search(len(t.start), func(i int) bool { return t.start[i] > k }) - 1
	if i < 0 {
		return ""
	}
	return db.names[t.id[i]]
}

// place 返回可以给人看的来源：内网地址原样显示，公网地址只给地区。
// 内网设备使用公网 IPv6 时也不显示地址，只写“局域网”。
func place(ip netip.Addr) string {
	switch {
	case !ip.IsValid():
		return "未知"
	case isPrivate(ip):
		return ip.String()
	case isLAN(ip):
		return "局域网"
	}
	if name := loadGeo().lookup(ip); name != "" {
		return name
	}
	return "公网"
}
