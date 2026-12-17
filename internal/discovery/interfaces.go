package discovery

import (
	"fmt"
	"net"
	"sort"
)

// BroadcastTarget pairs a healthy active IPv4 interface with its computed directed broadcast IP.
type BroadcastTarget struct {
	InterfaceName string
	LocalIP       net.IP
	BroadcastIP   net.IP
}

// ComputeBroadcastIPv4 calculates the directed IPv4 broadcast address for ip and mask.
// Returns nil if ip or mask is not a valid IPv4 subnet.
func ComputeBroadcastIPv4(ip net.IP, mask net.IPMask) net.IP {
	ip4 := ip.To4()
	if ip4 == nil || len(mask) != net.IPv4len {
		return nil
	}
	ones, bits := mask.Size()
	if bits != 32 || ones == 0 || ones == 32 {
		return nil
	}
	bcast := make(net.IP, net.IPv4len)
	for i := 0; i < net.IPv4len; i++ {
		bcast[i] = ip4[i] | ^mask[i]
	}
	return bcast
}

// EnumerateBroadcastTargets inspects host network interfaces and returns directed
// IPv4 broadcast addresses for active non-loopback interfaces. Per-interface errors
// (such as inaccessible virtual/VPN/Hyper-V/WSL adapters) are isolated and returned
// in errs without preventing healthy interfaces from being returned.
func EnumerateBroadcastTargets() ([]BroadcastTarget, []error) {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil, []error{fmt.Errorf("enumerate network interfaces: %w", err)}
	}
	return enumerateBroadcastTargetsFrom(ifaces, func(iface net.Interface) ([]net.Addr, error) {
		return iface.Addrs()
	})
}

func enumerateBroadcastTargetsFrom(
	ifaces []net.Interface,
	addrsFn func(net.Interface) ([]net.Addr, error),
) ([]BroadcastTarget, []error) {
	var targets []BroadcastTarget
	var errs []error
	seen := make(map[string]struct{})

	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 {
			continue
		}
		if iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := addrsFn(iface)
		if err != nil {
			// Isolate per-interface failures (e.g. transient VPN/Hyper-V/WSL adapters).
			errs = append(errs, fmt.Errorf("interface %q addrs: %w", iface.Name, err))
			continue
		}
		for _, a := range addrs {
			ipNet, ok := a.(*net.IPNet)
			if !ok || ipNet == nil {
				continue
			}
			ip4 := ipNet.IP.To4()
			if ip4 == nil || ip4.IsLoopback() || ip4.IsLinkLocalUnicast() {
				continue
			}
			bcast := ComputeBroadcastIPv4(ip4, ipNet.Mask)
			if bcast == nil {
				continue
			}
			key := bcast.String()
			if _, dup := seen[key]; dup {
				continue
			}
			seen[key] = struct{}{}
			targets = append(targets, BroadcastTarget{
				InterfaceName: iface.Name,
				LocalIP:       append(net.IP(nil), ip4...),
				BroadcastIP:   bcast,
			})
		}
	}

	sort.Slice(targets, func(i, j int) bool {
		return targets[i].BroadcastIP.String() < targets[j].BroadcastIP.String()
	})
	return targets, errs
}
