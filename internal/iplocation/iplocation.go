// Package iplocation names the approximate place and the network of an IPv4
// address from data inside the binary. It makes no network call. SOURCE names the data's origin.
package iplocation

import (
	"bytes"
	"compress/gzip"
	_ "embed"
	"io"
	"log/slog"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/lionsoul2014/ip2region/binding/golang/xdb"
)

//go:embed ip2region_v4.xdb.gz
var packed []byte

// The data takes 11 MB unpacked, so it is unpacked on first use only.
var data = sync.OnceValues(func() ([]byte, error) {
	r, err := gzip.NewReader(bytes.NewReader(packed))
	if err != nil {
		return nil, err
	}
	return io.ReadAll(r)
})

// Place is what an address says about where it is. The zero value means that
// the data has no answer, as for every public IPv6 address.
type Place struct {
	Internal bool   `json:"internal,omitempty"` // a private, loopback or link-local address
	Country  string `json:"country,omitempty"`  // ISO 3166-1 alpha-2
	Area     string `json:"area,omitempty"`     // region and city: Chinese in China, English elsewhere
	Operator string `json:"operator,omitempty"` // the network it belongs to, in the same language
}

var shared = netip.MustParsePrefix("100.64.0.0/10") // RFC 6598, used inside carriers and overlay networks

// Describe is the one answer for every page that shows an address. It is nil
// only when there is no address: not recorded, or removed after its retention.
func Describe(address string) *Place {
	ip, err := netip.ParseAddr(address)
	if err != nil {
		return nil
	}
	ip = ip.Unmap()
	if ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() || shared.Contains(ip) {
		return &Place{Internal: true}
	}
	place := lookup(ip)
	return &place
}

// warned keeps a damaged file from filling the log: every page asks for places.
var warned atomic.Bool

func warn(err error) {
	if !warned.Swap(true) {
		slog.Warn("the bundled IP location data cannot be read; addresses show no location", "err", err)
	}
}

func lookup(ip netip.Addr) Place {
	if !ip.Is4() {
		return Place{}
	}
	content, err := data()
	if err != nil {
		warn(err)
		return Place{}
	}
	// A searcher counts its reads, so it is not shared between calls.
	s, err := xdb.NewWithBuffer(xdb.IPv4, content)
	if err != nil {
		warn(err)
		return Place{}
	}
	raw, err := s.Search(ip.AsSlice())
	if err != nil {
		warn(err)
		return Place{}
	}
	return parse(raw)
}

// parse reads Country|Region|City|Operator|ISO code, where 0 means unknown.
func parse(raw string) Place {
	f := strings.Split(raw, "|")
	if len(f) != 5 || len(f[4]) != 2 {
		return Place{}
	}
	for i := range f {
		if f[i] = strings.TrimSpace(f[i]); f[i] == "0" {
			f[i] = ""
		}
	}
	region, city := f[1], f[2]
	p := Place{Country: f[4], Operator: f[3]}
	switch {
	case strings.HasPrefix(city, region): // also 上海 and 上海市, or no region
		p.Area = city
	case city == "":
		p.Area = region
	case f[4] == "CN":
		p.Area = region + city
	default:
		p.Area = city + ", " + region
	}
	return p
}
