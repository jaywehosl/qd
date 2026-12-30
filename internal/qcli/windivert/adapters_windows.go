package windivert

import (
	"net/netip"
	"slices"
	"unsafe"

	"github.com/jaywehosl/qd/internal/ippkt"
	"golang.org/x/sys/windows"
)

type Interface struct {
	Index    uint32 `json:"index"`
	Index6   uint32 `json:"index6"`
	MTU      uint32 `json:"mtu"`
	IPv4     int    `json:"ipv4"`
	IPv6     int    `json:"ipv6"`
	Local6   int    `json:"local6"`
	Gateway4 bool   `json:"gateway4"`
	Gateway6 bool   `json:"gateway6"`
	Overlap  bool   `json:"overlap"`
}

type adapters struct {
	list   []Interface
	owners map[netip.Addr]uint32
}

func readAdapters() (adapters, error) {
	const flags = windows.GAA_FLAG_SKIP_ANYCAST | windows.GAA_FLAG_SKIP_MULTICAST | windows.GAA_FLAG_SKIP_DNS_SERVER |
		windows.GAA_FLAG_SKIP_FRIENDLY_NAME | windows.GAA_FLAG_INCLUDE_GATEWAYS
	size := uint32(15 << 10)
	for {
		buf := make([]byte, size)
		first := (*windows.IpAdapterAddresses)(unsafe.Pointer(&buf[0]))
		err := windows.GetAdaptersAddresses(windows.AF_UNSPEC, flags, 0, first, &size)
		if err == windows.ERROR_BUFFER_OVERFLOW && size > uint32(len(buf)) {
			continue
		}
		if err == windows.ERROR_NO_DATA {
			return collect(nil), nil
		}
		if err != nil {
			return adapters{}, err
		}
		return collect(first), nil
	}
}

func collect(first *windows.IpAdapterAddresses) adapters {
	result := adapters{list: []Interface{}, owners: make(map[netip.Addr]uint32)}
	for item := first; item != nil; item = item.Next {
		if item.OperStatus != windows.IfOperStatusUp || item.IfType == windows.IF_TYPE_SOFTWARE_LOOPBACK {
			continue
		}
		link := Interface{Index: item.IfIndex, Index6: item.Ipv6IfIndex, MTU: item.Mtu}
		for u := item.FirstUnicastAddress; u != nil; u = u.Next {
			if u.DadState != windows.IpDadStatePreferred && u.DadState != windows.IpDadStateDeprecated {
				continue
			}
			addr, ok := netip.AddrFromSlice(u.Address.IP())
			if !ok || addr.IsUnspecified() || addr.IsMulticast() || addr.IsLoopback() {
				continue
			}
			idx := link.Index
			if addr.Is4() {
				link.IPv4++
				if p := netip.PrefixFrom(addr, int(u.OnLinkPrefixLength)); p.IsValid() && p.Bits() > 0 && p.Overlaps(ippkt.StandIn) {
					link.Overlap = true
				}
			} else {
				idx = link.Index6
				if addr.IsLinkLocalUnicast() || addr.IsPrivate() {
					link.Local6++
				} else {
					link.IPv6++
				}
			}
			if idx == 0 {
				continue
			}
			if previous, exists := result.owners[addr]; exists && previous != idx {
				result.owners[addr] = 0
			} else {
				result.owners[addr] = idx
			}
		}
		for g := item.FirstGatewayAddress; g != nil; g = g.Next {
			ip, ok := netip.AddrFromSlice(g.Address.IP())
			if !ok || ip.IsUnspecified() {
				continue
			}
			if ip.Is4() {
				link.Gateway4 = true
			} else {
				link.Gateway6 = true
			}
		}
		if link.IPv4+link.IPv6+link.Local6 > 0 {
			result.list = append(result.list, link)
		}
	}
	slices.SortFunc(result.list, func(a, b Interface) int { return int(a.Index) - int(b.Index) })
	return result
}
