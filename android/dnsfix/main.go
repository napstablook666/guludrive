// dnsfix is a tiny local DNS forwarder for running static Go binaries on
// Android. A CGO-free Go binary built for GOOS=linux cannot read Android's
// per-network DNS settings, so when /etc/resolv.conf is absent it sends all
// queries to 127.0.0.1:53 / [::1]:53. dnsfix listens there and relays DNS over
// UDP and TCP (EDNS0 preserved, truncation retried by the client) to the real
// upstream resolvers passed with -upstream.
package main

import (
	"encoding/binary"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"strings"
	"sync/atomic"
	"time"
)

var (
	upstreams    []string
	preferred    atomic.Int32
	queryTimeout = 2500 * time.Millisecond
)

func main() {
	listenFlag := flag.String("listen", "127.0.0.1:53,[::1]:53", "comma-separated listen addresses (UDP and TCP)")
	upstreamFlag := flag.String("upstream", "", "comma-separated upstream DNS servers")
	flag.Parse()

	for _, s := range strings.Split(*upstreamFlag, ",") {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		if _, _, err := net.SplitHostPort(s); err != nil {
			s = net.JoinHostPort(s, "53")
		}
		upstreams = append(upstreams, s)
	}
	if len(upstreams) == 0 {
		fmt.Fprintln(os.Stderr, "dnsfix: -upstream is empty")
		os.Exit(2)
	}
	log.Printf("dnsfix: upstreams=%s", strings.Join(upstreams, ","))

	started := 0
	for _, addr := range strings.Split(*listenFlag, ",") {
		addr = strings.TrimSpace(addr)
		if addr == "" {
			continue
		}
		if pc, err := net.ListenPacket("udp", addr); err != nil {
			log.Printf("dnsfix: udp %s: %v", addr, err)
		} else {
			started++
			go serveUDP(pc)
			log.Printf("dnsfix: udp listening on %s", addr)
		}
		if ln, err := net.Listen("tcp", addr); err != nil {
			log.Printf("dnsfix: tcp %s: %v", addr, err)
		} else {
			started++
			go serveTCP(ln)
			log.Printf("dnsfix: tcp listening on %s", addr)
		}
	}
	if started == 0 {
		log.Fatal("dnsfix: could not listen on any address (port 53 in use or not permitted)")
	}
	select {}
}

func serveUDP(pc net.PacketConn) {
	buf := make([]byte, 65535)
	for {
		n, addr, err := pc.ReadFrom(buf)
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			continue
		}
		q := append([]byte(nil), buf[:n]...)
		go func() {
			resp, err := exchangeUDP(q)
			if err != nil {
				return
			}
			_, _ = pc.WriteTo(resp, addr)
		}()
	}
}

func exchangeUDP(q []byte) ([]byte, error) {
	start := int(preferred.Load()) % len(upstreams)
	var lastErr error
	for i := 0; i < len(upstreams); i++ {
		idx := (start + i) % len(upstreams)
		conn, err := net.DialTimeout("udp", upstreams[idx], queryTimeout)
		if err != nil {
			lastErr = err
			continue
		}
		_ = conn.SetDeadline(time.Now().Add(queryTimeout))
		if _, err = conn.Write(q); err != nil {
			conn.Close()
			lastErr = err
			continue
		}
		buf := make([]byte, 65535)
		n, err := conn.Read(buf)
		conn.Close()
		if err != nil {
			lastErr = err
			continue
		}
		resp := buf[:n]
		if !validResponse(q, resp) {
			lastErr = errors.New("upstream returned an unusable response")
			continue
		}
		preferred.Store(int32(idx))
		return resp, nil
	}
	return nil, lastErr
}

func validResponse(q, resp []byte) bool {
	if len(q) < 12 || len(resp) < 12 {
		return false
	}
	if q[0] != resp[0] || q[1] != resp[1] {
		return false
	}
	if resp[2]&0x80 == 0 { // QR bit must be set
		return false
	}
	rcode := resp[3] & 0x0f
	if rcode == 2 || rcode == 5 { // SERVFAIL / REFUSED: try the next upstream
		return false
	}
	return true
}

func serveTCP(ln net.Listener) {
	for {
		c, err := ln.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			continue
		}
		go handleTCP(c)
	}
}

func handleTCP(c net.Conn) {
	defer c.Close()
	for {
		_ = c.SetDeadline(time.Now().Add(30 * time.Second))
		var lb [2]byte
		if _, err := io.ReadFull(c, lb[:]); err != nil {
			return
		}
		l := int(binary.BigEndian.Uint16(lb[:]))
		if l == 0 {
			return
		}
		q := make([]byte, l)
		if _, err := io.ReadFull(c, q); err != nil {
			return
		}
		resp, err := exchangeTCP(q)
		if err != nil {
			return
		}
		var out [2]byte
		binary.BigEndian.PutUint16(out[:], uint16(len(resp)))
		if _, err := c.Write(append(out[:], resp...)); err != nil {
			return
		}
	}
}

func exchangeTCP(q []byte) ([]byte, error) {
	start := int(preferred.Load()) % len(upstreams)
	var lastErr error
	for i := 0; i < len(upstreams); i++ {
		idx := (start + i) % len(upstreams)
		conn, err := net.DialTimeout("tcp", upstreams[idx], queryTimeout)
		if err != nil {
			lastErr = err
			continue
		}
		_ = conn.SetDeadline(time.Now().Add(queryTimeout))
		var out [2]byte
		binary.BigEndian.PutUint16(out[:], uint16(len(q)))
		if _, err = conn.Write(append(out[:], q...)); err != nil {
			conn.Close()
			lastErr = err
			continue
		}
		var lb [2]byte
		if _, err = io.ReadFull(conn, lb[:]); err != nil {
			conn.Close()
			lastErr = err
			continue
		}
		l := int(binary.BigEndian.Uint16(lb[:]))
		resp := make([]byte, l)
		if _, err = io.ReadFull(conn, resp); err != nil {
			conn.Close()
			lastErr = err
			continue
		}
		conn.Close()
		if !validResponse(q, resp) {
			lastErr = errors.New("upstream returned an unusable response")
			continue
		}
		preferred.Store(int32(idx))
		return resp, nil
	}
	return nil, lastErr
}
