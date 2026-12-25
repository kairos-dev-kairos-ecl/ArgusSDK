//go:build linux

package euc

import (
	"context"
	"encoding/binary"
	"errors"
	"strings"
	"syscall"
	"time"

	"go.uber.org/zap"
)

const (
	// ethPIP is ETH_P_IP (0x0800) for AF_PACKET sockets.
	ethPIP = 0x0800

	// dnsHeaderLen is the fixed RFC 1035 DNS header size in bytes.
	dnsHeaderLen = 12

	// dnsPort is UDP destination port 53.
	dnsPort = 53

	// ipProtoUDP is IPv4 protocol number 17 (UDP).
	ipProtoUDP = 17

	// dnsDedupeTTL is the suppression window for repeated DNS query observations.
	dnsDedupeTTL = 60 * time.Second
)

// htons converts a 16-bit host-order integer to network byte order.
func htons(v uint16) uint16 {
	var b [2]byte
	binary.BigEndian.PutUint16(b[:], v)
	return binary.NativeEndian.Uint16(b[:])
}

// parseDNSQueryName parses the first QNAME from a raw RFC 1035 UDP DNS payload.
// It verifies QR == 0 (query) and QDCOUNT >= 1, rejects compression pointers
// (high bits 0xC0) so malformed packets cannot loop or panic, and bounds the
// total hostname length to maxHostLen (253).
func parseDNSQueryName(udpPayload []byte) (string, bool) {
	if len(udpPayload) < dnsHeaderLen {
		return "", false
	}

	flags := binary.BigEndian.Uint16(udpPayload[2:4])
	if (flags & 0x8000) != 0 {
		// QR == 1 (response), not a query.
		return "", false
	}

	qdcount := binary.BigEndian.Uint16(udpPayload[4:6])
	if qdcount < 1 {
		return "", false
	}

	var b strings.Builder
	offset := dnsHeaderLen
	terminated := false

	for offset < len(udpPayload) {
		labelLen := int(udpPayload[offset])
		if labelLen == 0 {
			terminated = true
			break
		}
		// Reject compression pointers and reserved label types (RFC 1035 section 4.1.4).
		if (labelLen & 0xC0) != 0 {
			return "", false
		}
		if labelLen > 63 {
			return "", false
		}
		if offset+1+labelLen > len(udpPayload) {
			return "", false
		}

		if b.Len() > 0 {
			if b.Len()+1+labelLen > maxHostLen {
				return "", false
			}
			b.WriteByte('.')
		} else if labelLen > maxHostLen {
			return "", false
		}

		b.Write(udpPayload[offset+1 : offset+1+labelLen])
		offset += 1 + labelLen
	}

	if !terminated || b.Len() == 0 {
		return "", false
	}

	return strings.ToLower(b.String()), true
}

// startLinuxDNSSniffer optionally opens an AF_PACKET/SOCK_DGRAM socket to
// observe outbound UDP/53 DNS queries in real time. When CAP_NET_RAW is absent
// (EPERM/EACCES), it logs at Debug level and returns cleanly without marking
// the collector degraded.
func (c *linuxCollector) startLinuxDNSSniffer(ctx context.Context, out chan<- Observation) {
	fd, err := syscall.Socket(syscall.AF_PACKET, syscall.SOCK_DGRAM, int(htons(ethPIP)))
	if err != nil {
		if errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.EACCES) {
			c.log.Debug("AF_PACKET DNS sniffer unavailable (CAP_NET_RAW absent); relying on gopsutil+dnsCache")
			return
		}
		c.log.Debug("AF_PACKET DNS sniffer socket failed", zap.Error(err))
		return
	}
	defer syscall.Close(fd)

	tv := syscall.Timeval{Sec: 1, Usec: 0}
	_ = syscall.SetsockoptTimeval(fd, syscall.SOL_SOCKET, syscall.SO_RCVTIMEO, &tv)

	buf := make([]byte, 4096)
	seen := make(map[string]time.Time)

	for {
		if ctx.Err() != nil {
			return
		}

		n, _, err := syscall.Recvfrom(fd, buf, 0)
		if err != nil {
			if errors.Is(err, syscall.EAGAIN) || errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EINTR) {
				continue
			}
			if ctx.Err() != nil {
				return
			}
			c.log.Debug("AF_PACKET DNS sniffer recv error", zap.Error(err))
			return
		}

		if n < 20 {
			continue
		}
		// IPv4 header validation.
		if (buf[0] >> 4) != 4 {
			continue
		}
		ihl := int(buf[0]&0x0F) * 4
		if ihl < 20 || n < ihl+8 {
			continue
		}
		if buf[9] != ipProtoUDP {
			continue
		}

		// UDP destination port == 53.
		dstPort := binary.BigEndian.Uint16(buf[ihl+2 : ihl+4])
		if dstPort != dnsPort {
			continue
		}

		qname, ok := parseDNSQueryName(buf[ihl+8 : n])
		if !ok {
			continue
		}

		endpoints, _ := c.currentWatch()
		if !matchHost(qname, endpoints) {
			continue
		}

		now := time.Now()
		for k, ts := range seen {
			if now.Sub(ts) >= dnsDedupeTTL {
				delete(seen, k)
			}
		}
		if ts, ok := seen[qname]; ok && now.Sub(ts) < dnsDedupeTTL {
			continue
		}
		seen[qname] = now

		obs := Observation{
			ConnectedHost: qname,
			IsLocal:       false,
		}
		select {
		case out <- obs:
		case <-ctx.Done():
			return
		}
	}
}
