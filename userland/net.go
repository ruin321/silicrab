package main

// net.go -- bring the network up without busybox, udhcpc or `ip`.
//
// A container runtime (Droidspaces, Docker-ish things, QEMU with a user net)
// hands the booted system an ethernet interface and a DHCP server, then expects
// the guest to configure itself.  Our userland has no dhcp client and no `ip`,
// so until now the box came up with an interface but no address and no route:
// `scrab sync https://...` died with "network is unreachable" while the host
// side had a perfectly good bridge.  This file is the missing piece: a small
// DHCP client (raw AF_PACKET frames, no deps) plus address/netmask/route setup
// through ioctl and netlink, and it also writes /etc/resolv.conf.

import (
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"net"
	"os"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

const (
	dhcpDiscover = 1
	dhcpOffer    = 2
	dhcpRequest  = 3
	dhcpAck      = 5
)

type dhcpLease struct {
	ip      net.IP
	mask    net.IP
	router  net.IP
	dns     []net.IP
	server  net.IP
	leaseS  uint32
	iface   string
	hasAddr bool
}

func cmdDhcp(args []string) int {
	iface := "eth0"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		iface = args[0]
	}
	lease, err := dhcpAcquire(iface, 12*time.Second)
	if err != nil {
		fmt.Fprintf(os.Stderr, "dhcp: %v\n", err)
		return 1
	}
	if err := applyLease(lease); err != nil {
		fmt.Fprintf(os.Stderr, "dhcp: %v\n", err)
		return 1
	}
	fmt.Printf("dhcp: %s %s/%s gw %s dns %s\n", iface, lease.ip, maskString(lease.mask), lease.router, joinIPs(lease.dns))
	return 0
}

// ensureNetwork is what init calls: if the interface has no IPv4 address yet,
// ask for one, then make sure a working resolver is in place.
func ensureNetwork() {
	fixResolver(nil)
	for _, iface := range []string{"eth0", "enp0s3", "ens3"} {
		if _, err := os.Stat("/sys/class/net/" + iface); err != nil {
			continue
		}
		if ip, err := ifaceIPv4(iface); err == nil && ip != nil && !ip.IsUnspecified() {
			fixResolver(nil)
			return
		}
		// Under emulation the NIC only starts its link watchdog once it is
		// administratively up, and negotiation can take seconds; a discover sent
		// into a carrierless port is simply lost, so wait for the carrier first.
		waitCarrier(iface, 12*time.Second)
		lease, err := dhcpAcquire(iface, 15*time.Second)
		if err != nil {
			continue
		}
		if err := applyLease(lease); err != nil {
			fmt.Fprintf(os.Stderr, "init: dhcp on %s: %v\n", iface, err)
			continue
		}
		fmt.Printf("init: network up on %s: %s gw %s\n", iface, lease.ip, lease.router)
		fixResolver(lease.dns)
		return
	}
}

// fixResolver writes /etc/resolv.conf from what the DHCP lease actually
// handed out. A rootfs that ships a hardcoded resolver is wrong on most
// networks: under QEMU's user-mode networking, for instance, only 10.0.2.3
// answers, so nameserver 1.1.1.1 resolves nothing and every sync dies with
// "no such host". Only fall back to public resolvers when the lease carried
// no option 6 at all, and leave a file with a nameserver alone in that case.
func fixResolver(dns []net.IP) {
	var body strings.Builder
	for _, ip := range dns {
		if ip == nil {
			continue
		}
		fmt.Fprintf(&body, "nameserver %s\n", ip)
	}
	if body.Len() == 0 {
		if f, err := os.Open("/etc/resolv.conf"); err == nil {
			f.Close()
			return
		}
		body.WriteString("nameserver 1.1.1.1\nnameserver 8.8.8.8\n")
	}
	os.Remove("/etc/resolv.conf")
	if err := os.WriteFile("/etc/resolv.conf", []byte(body.String()), 0644); err != nil {
		fmt.Fprintf(os.Stderr, "init: /etc/resolv.conf: %v\n", err)
	}
}

func joinIPs(ips []net.IP) string {
	var out []string
	for _, ip := range ips {
		out = append(out, ip.String())
	}
	return strings.Join(out, ",")
}

func maskString(m net.IP) string {
	if m == nil {
		return "-"
	}
	return m.String()
}

func htons(v uint16) uint16 { return v<<8 | v>>8 }

// ---- DHCP ----

const (
	siocgifindex  = 0x8933
	siocgifhwaddr = 0x8927
	siocgifflags  = 0x8913
	siocsifflags  = 0x8914
)

// ifaceNet reads an interface's index and hardware address with ioctl. Calling
// net.InterfaceByName would do the same thing, but it resolves interfaces
// through netlink and on a kernel this small that lookup fails outright
// ("route ip+net: no such network interface") while /sys/class/net/eth0 is
// plainly present -- the interface is there, only the lookup is not.
func ifaceNet(iface string) (int, net.HardwareAddr, error) {
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_DGRAM, 0)
	if err != nil {
		return 0, nil, err
	}
	defer syscall.Close(fd)

	var ifr [32]byte
	copy(ifr[:16], iface)
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd),
		uintptr(siocgifindex), uintptr(unsafePointer(&ifr))); errno != 0 {
		return 0, nil, fmt.Errorf("SIOCGIFINDEX %s: %w", iface, errno)
	}
	index := int(int32(binary.LittleEndian.Uint32(ifr[16:20])))

	// struct ifreq again: name[16], then a sockaddr whose family is at 16 and
	// whose data starts at 18 -- where an ethernet address lives.
	var hw [32]byte
	copy(hw[:16], iface)
	mac := net.HardwareAddr{0x02, 0x00, 0x00, 0x00, 0x00, 0x01}
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd),
		uintptr(siocgifhwaddr), uintptr(unsafePointer(&hw))); errno == 0 {
		mac = net.HardwareAddr(append([]byte(nil), hw[18:24]...))
	}
	return index, mac, nil
}

// waitCarrier blocks until /sys/class/net/<iface>/carrier reads 1, the link is
// administratively down, or the deadline passes.
func waitCarrier(iface string, timeout time.Duration) bool {
	path := "/sys/class/net/" + iface + "/carrier"
	deadline := time.Now().Add(timeout)
	for {
		if b, err := os.ReadFile(path); err == nil && len(b) > 0 && b[0] == '1' {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// setIfaceUp raises IFF_UP. A freshly probed interface is administratively
// down, and the kernel drops sends on a down interface, so a DHCP discover sent
// first simply never leaves the box -- which is what "no DHCP answer" was.
func setIfaceUp(iface string) error {
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_DGRAM, 0)
	if err != nil {
		return err
	}
	defer syscall.Close(fd)

	var ifr [32]byte
	copy(ifr[:16], iface)
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd),
		uintptr(siocgifflags), uintptr(unsafePointer(&ifr))); errno != 0 {
		return fmt.Errorf("SIOCGIFFLAGS %s: %w", iface, errno)
	}
	flags := binary.LittleEndian.Uint16(ifr[16:18])
	flags |= 0x1 // IFF_UP
	binary.LittleEndian.PutUint16(ifr[16:18], flags)
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd),
		uintptr(siocsifflags), uintptr(unsafePointer(&ifr))); errno != 0 {
		return fmt.Errorf("SIOCSIFFLAGS %s: %w", iface, errno)
	}
	return nil
}

func dhcpAcquire(iface string, timeout time.Duration) (*dhcpLease, error) {
	idx, mac, err := ifaceNet(iface)
	if err != nil {
		return nil, err
	}
	if err := setIfaceUp(iface); err != nil {
		return nil, err
	}
	fd, err := syscall.Socket(syscall.AF_PACKET, syscall.SOCK_DGRAM, int(htons(0x0800)))
	if err != nil {
		return nil, fmt.Errorf("open packet socket: %w", err)
	}
	defer syscall.Close(fd)
	_ = syscall.SetsockoptInt(fd, syscall.SOL_SOCKET, syscall.SO_BROADCAST, 1)
	_ = syscall.Bind(fd, &syscall.SockaddrLinklayer{Protocol: htons(0x0800), Ifindex: idx})

	var xid [4]byte
	_, _ = rand.Read(xid[:])

	deadline := time.Now().Add(timeout)
	sendDiscover := func() {
		pkt := buildDHCPPacket(mac, xid, dhcpDiscover, nil, nil, nil)
		dst := &syscall.SockaddrLinklayer{
			Protocol: htons(0x0800),
			Ifindex:  idx,
			Halen:    6,
			Addr:     [8]byte{0xff, 0xff, 0xff, 0xff, 0xff, 0xff},
		}
		_ = syscall.Sendto(fd, pkt, 0, dst)
	}
	sendDiscover()

	buf := make([]byte, 2048)
	offer := &dhcpLease{iface: iface}
	for time.Now().Before(deadline) {
		_ = syscall.SetsockoptTimeval(fd, syscall.SOL_SOCKET, syscall.SO_RCVTIMEO,
			&syscall.Timeval{Sec: 1})
		n, _, err := syscall.Recvfrom(fd, buf, 0)
		if err != nil || n < 240 {
			continue
		}
		msg, ok := parseDHCP(buf[:n])
		if !ok || msg.xid != xid {
			continue
		}
		switch msg.kind {
		case dhcpOffer:
			offer.ip = msg.yiaddr
			offer.mask = msg.mask
			offer.router = msg.router
			offer.dns = msg.dns
			offer.server = msg.server
			offer.leaseS = msg.leaseS
			// ask for exactly what was offered
			req := buildDHCPPacket(mac, xid, dhcpRequest, offer.ip, offer.server, nil)
			_ = syscall.Sendto(fd, req, 0, &syscall.SockaddrLinklayer{
				Protocol: htons(0x0800),
				Ifindex:  idx,
				Halen:    6,
				Addr:     [8]byte{0xff, 0xff, 0xff, 0xff, 0xff, 0xff},
			})
		case dhcpAck:
			if offer.ip == nil || msg.yiaddr == nil {
				continue
			}
			if offer.mask == nil {
				offer.mask = msg.mask
			}
			if offer.router == nil {
				offer.router = msg.router
			}
			if len(offer.dns) == 0 {
				offer.dns = msg.dns
			}
			offer.hasAddr = true
			if offer.mask == nil {
				offer.mask = net.IPv4(255, 255, 0, 0)
			}
			if offer.router == nil {
				offer.router = discoverGateway(offer.ip, offer.mask)
			}
			if len(offer.dns) == 0 && offer.router != nil {
				offer.dns = []net.IP{offer.router}
			}
			return offer, nil
		}
		if time.Since(deadline.Add(-timeout)) > timeout/2 {
			sendDiscover()
		}
	}
	return nil, fmt.Errorf("no DHCP answer on %s (is the server reachable?)", iface)
}

type dhcpMsg struct {
	kind   byte
	xid    [4]byte
	yiaddr net.IP
	mask   net.IP
	router net.IP
	dns    []net.IP
	server net.IP
	leaseS uint32
}

func parseDHCP(pkt []byte) (*dhcpMsg, bool) {
	// strip IPv4 header
	if len(pkt) < 20 || pkt[0]>>4 != 4 {
		return nil, false
	}
	ihl := int(pkt[0]&0x0f) * 4
	if len(pkt) < ihl+8 {
		return nil, false
	}
	if pkt[9] != 17 { // UDP
		return nil, false
	}
	udp := pkt[ihl:]
	dport := binary.BigEndian.Uint16(udp[2:4])
	if dport != 68 && dport != 67 {
		// DHCP servers answer to 68; accept either to be tolerant
	}
	payload := udp[8:]
	if len(payload) < 236 {
		return nil, false
	}
	if binary.BigEndian.Uint32(payload[236:240]) != 0x63825363 {
		return nil, false
	}
	m := &dhcpMsg{}
	copy(m.xid[:], payload[4:8])
	m.yiaddr = net.IPv4(payload[16], payload[17], payload[18], payload[19])
	opts := payload[240:]
	for i := 0; i < len(opts); {
		code := opts[i]
		if code == 0 {
			i++
			continue
		}
		if code == 255 {
			break
		}
		if i+1 >= len(opts) {
			break
		}
		l := int(opts[i+1])
		if i+2+l > len(opts) {
			break
		}
		val := opts[i+2 : i+2+l]
		switch code {
		case 53:
			if l >= 1 {
				m.kind = val[0]
			}
		case 1:
			if l >= 4 {
				m.mask = net.IPv4(val[0], val[1], val[2], val[3])
			}
		case 3:
			if l >= 4 {
				m.router = net.IPv4(val[0], val[1], val[2], val[3])
			}
		case 6:
			for j := 0; j+4 <= l; j += 4 {
				m.dns = append(m.dns, net.IPv4(val[j], val[j+1], val[j+2], val[j+3]))
			}
		case 54:
			if l >= 4 {
				m.server = net.IPv4(val[0], val[1], val[2], val[3])
			}
		case 51:
			if l >= 4 {
				m.leaseS = binary.BigEndian.Uint32(val)
			}
		}
		i += 2 + l
	}
	return m, m.kind != 0
}

// buildDHCPPacket wraps a BOOTP/DHCP message in IPv4+UDP for AF_PACKET.
func buildDHCPPacket(mac net.HardwareAddr, xid [4]byte, kind byte, requested, server net.IP, _ []byte) []byte {
	body := make([]byte, 240)
	body[0] = 1 // BOOTREQUEST
	body[1] = 1 // ethernet
	body[2] = 6
	copy(body[4:8], xid[:])
	body[10] = 0x80 // broadcast flag
	copy(body[28:34], mac)
	binary.BigEndian.PutUint32(body[236:240], 0x63825363)

	var opts []byte
	opts = append(opts, 53, 1, kind)
	if requested != nil {
		opts = append(opts, 50, 4)
		opts = append(opts, requested.To4()...)
	}
	if server != nil {
		opts = append(opts, 54, 4)
		opts = append(opts, server.To4()...)
	}
	// parameter request list: mask, router, dns, lease
	opts = append(opts, 55, 4, 1, 3, 6, 51)
	opts = append(opts, 255)

	payload := append(body, opts...)

	udp := make([]byte, 8)
	binary.BigEndian.PutUint16(udp[0:2], 68)
	binary.BigEndian.PutUint16(udp[2:4], 67)
	binary.BigEndian.PutUint16(udp[4:6], uint16(len(payload)+8))
	// checksum 0 is legal for IPv4 UDP

	ip := make([]byte, 20)
	ip[0] = 0x45
	binary.BigEndian.PutUint16(ip[2:4], uint16(20+len(udp)+len(payload)))
	ip[8] = 64
	ip[9] = 17
	copy(ip[12:16], net.IPv4zero.To4())
	copy(ip[16:20], net.IPv4bcast.To4())
	binary.BigEndian.PutUint16(ip[10:12], ipChecksum(ip))

	return append(append(ip, udp...), payload...)
}

func ipChecksum(b []byte) uint16 {
	var sum uint32
	for i := 0; i+1 < len(b); i += 2 {
		sum += uint32(b[i])<<8 | uint32(b[i+1])
	}
	if len(b)%2 == 1 {
		sum += uint32(b[len(b)-1]) << 8
	}
	for sum>>16 != 0 {
		sum = (sum & 0xffff) + (sum >> 16)
	}
	return ^uint16(sum)
}

func discoverGateway(ip, mask net.IP) net.IP {
	ip4, mask4 := ip.To4(), mask.To4()
	if ip4 == nil || mask4 == nil {
		return nil
	}
	gw := make(net.IP, 4)
	for i := 0; i < 4; i++ {
		gw[i] = ip4[i]&mask4[i] | ^mask4[i]
	}
	// a /31 or /32 has no room for a gateway
	if gw.Equal(ip) {
		return nil
	}
	return gw
}

// ---- applying the lease ----

func applyLease(l *dhcpLease) error {
	if l.ip == nil {
		return fmt.Errorf("empty lease")
	}
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_DGRAM, 0)
	if err != nil {
		return err
	}
	defer syscall.Close(fd)

	if err := ioctlIfreq(fd, syscall.SIOCSIFADDR, l.iface, l.ip.To4()); err != nil {
		return fmt.Errorf("set address: %w", err)
	}
	if l.mask != nil {
		if err := ioctlIfreq(fd, syscall.SIOCSIFNETMASK, l.iface, l.mask.To4()); err != nil {
			return fmt.Errorf("set netmask: %w", err)
		}
	}
	// bring the interface up
	var ifr [32]byte
	copy(ifr[:16], l.iface)
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), uintptr(syscall.SIOCGIFFLAGS), uintptr(unsafePointer(&ifr)))
	if errno == 0 {
		flags := binary.LittleEndian.Uint16(ifr[16:18])
		flags |= syscall.IFF_UP | syscall.IFF_RUNNING | syscall.IFF_BROADCAST
		binary.LittleEndian.PutUint16(ifr[16:18], flags)
		_, _, _ = syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), uintptr(syscall.SIOCSIFFLAGS), uintptr(unsafePointer(&ifr)))
	}
	if l.router != nil {
		if err := addDefaultRoute(l.iface, l.router.To4()); err != nil {
			return fmt.Errorf("add default route: %w", err)
		}
	}
	writeResolver(l.dns)
	return nil
}

// ioctlIfreq sets an address-ish field.  struct ifreq is name[16] followed by a
// union that starts with sockaddr_in, so the address lives at offset 20 and the
// family at offset 16 -- getting that wrong is the "invalid argument" ioctl.
func ioctlIfreq(fd int, req uintptr, iface string, addr net.IP) error {
	var ifr [32]byte
	copy(ifr[:16], iface)
	binary.LittleEndian.PutUint16(ifr[16:18], syscall.AF_INET)
	copy(ifr[20:24], addr.To4())
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), req, uintptr(unsafePointer(&ifr)))
	if errno != 0 {
		return errno
	}
	return nil
}

// addDefaultRoute programs 0.0.0.0/0 via gw dev iface with a netlink message.
func addDefaultRoute(iface string, gw net.IP) error {
	idx, _, err := ifaceNet(iface)
	if err != nil {
		return err
	}
	fd, err := syscall.Socket(syscall.AF_NETLINK, syscall.SOCK_RAW, syscall.NETLINK_ROUTE)
	if err != nil {
		return err
	}
	defer syscall.Close(fd)

	type nlattr struct {
		typ, len uint16
		data     []byte
	}
	attr := func(typ uint16, data []byte) nlattr {
		l := 4 + len(data)
		l = (l + 3) & ^3
		return nlattr{typ: typ, len: uint16(l), data: data}
	}
	dst := attr(1 /*RTA_DST*/, []byte{0, 0, 0, 0})
	gateway := attr(5 /*RTA_GATEWAY*/, gw)
	oif := attr(4 /*RTA_OIF*/, []byte{byte(idx), byte(idx >> 8), byte(idx >> 16), byte(idx >> 24)})

	var payload []byte
	for _, a := range []nlattr{dst, gateway, oif} {
		hdr := make([]byte, 4)
		binary.LittleEndian.PutUint16(hdr[0:2], a.len)
		binary.LittleEndian.PutUint16(hdr[2:4], a.typ)
		payload = append(payload, hdr...)
		payload = append(payload, a.data...)
		for len(payload)%4 != 0 {
			payload = append(payload, 0)
		}
	}

	// struct rtmsg: family, dst_len, src_len, tos, table, protocol, scope, type
	rtmsg := make([]byte, 12)
	rtmsg[0] = syscall.AF_INET
	rtmsg[1] = 0   // dst_len: 0 => default route
	rtmsg[4] = 254 // RT_TABLE_MAIN
	rtmsg[5] = 3   // RTPROT_BOOT
	rtmsg[6] = 0   // RT_SCOPE_UNIVERSE
	rtmsg[7] = 1   // RTN_UNICAST

	msg := append(rtmsg, payload...)
	hdr := make([]byte, 16)
	binary.LittleEndian.PutUint32(hdr[0:4], uint32(len(msg)+16))
	binary.LittleEndian.PutUint16(hdr[4:6], 24) // RTM_NEWROUTE
	binary.LittleEndian.PutUint16(hdr[6:8], 0x405) // REQUEST|ACK|CREATE
	binary.LittleEndian.PutUint32(hdr[8:12], 1)  // seq
	binary.LittleEndian.PutUint32(hdr[12:16], 0) // pid

	if err := syscall.Sendto(fd, append(hdr, msg...), 0, &syscall.SockaddrNetlink{Family: syscall.AF_NETLINK}); err != nil {
		return err
	}
	// read the ACK so a rejection is not silent
	buf := make([]byte, 4096)
	n, _, err := syscall.Recvfrom(fd, buf, 0)
	if err != nil {
		return nil
	}
	if n >= 20 {
		// nlmsgerr: error code at offset 16
		code := int32(binary.LittleEndian.Uint32(buf[16:20]))
		if code != 0 {
			return fmt.Errorf("netlink: %v", syscall.Errno(-code))
		}
	}
	return nil
}

func ifaceIPv4(iface string) (net.IP, error) {
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_DGRAM, 0)
	if err != nil {
		return nil, err
	}
	defer syscall.Close(fd)
	var ifr [32]byte
	copy(ifr[:16], iface)
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), uintptr(syscall.SIOCGIFADDR), uintptr(unsafePointer(&ifr)))
	if errno != 0 {
		return nil, errno
	}
	return net.IPv4(ifr[20], ifr[21], ifr[22], ifr[23]), nil
}

func writeResolver(dns []net.IP) {
	if len(dns) == 0 {
		dns = []net.IP{net.IPv4(1, 1, 1, 1)}
	}
	var b strings.Builder
	b.WriteString("# written by sx dhcp\n")
	for _, ip := range dns {
		fmt.Fprintf(&b, "nameserver %s\n", ip)
	}
	os.Remove("/etc/resolv.conf")
	_ = os.WriteFile("/etc/resolv.conf", []byte(b.String()), 0644)
}

// unsafePointer gives ioctl the raw address of a stack buffer.
func unsafePointer(p *[32]byte) unsafe.Pointer { return unsafe.Pointer(p) }
