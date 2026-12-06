package main

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"strings"
	"time"
)

// ptrLookup sends a DNS PTR query directly to a server (bypassing
// /etc/hosts, which inside a container maps its own IP to the container ID).
func ptrLookup(server, ip string) (string, error) {
	parts := strings.Split(ip, ".")
	if len(parts) != 4 {
		return "", errors.New("IPv4 only")
	}
	name := fmt.Sprintf("%s.%s.%s.%s.in-addr.arpa", parts[3], parts[2], parts[1], parts[0])
	q := []byte{0x13, 0x37, 0x01, 0x00, 0, 1, 0, 0, 0, 0, 0, 0} // id, RD, 1 question
	for _, l := range strings.Split(name, ".") {
		q = append(q, byte(len(l)))
		q = append(q, l...)
	}
	q = append(q, 0, 0, 12, 0, 1) // type PTR, class IN

	conn, err := net.DialTimeout("udp", server, time.Second)
	if err != nil {
		return "", err
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(time.Second))
	if _, err := conn.Write(q); err != nil {
		return "", err
	}
	buf := make([]byte, 512)
	n, err := conn.Read(buf)
	if err != nil {
		return "", err
	}
	msg := buf[:n]
	if n < 12 || binary.BigEndian.Uint16(msg[6:]) == 0 {
		return "", errors.New("no answer")
	}
	off := len(q) // the response echoes the question
	if _, off, err = readName(msg, off); err != nil {
		return "", err
	}
	if off+10 > len(msg) {
		return "", errors.New("short response")
	}
	off += 10 // type, class, ttl, length
	host, _, err := readName(msg, off)
	return host, err
}

// readName decodes a DNS name (with compression pointers).
func readName(msg []byte, off int) (string, int, error) {
	var labels []string
	end := -1
	for hops := 0; hops < 20; hops++ {
		if off >= len(msg) {
			return "", 0, errors.New("truncated name")
		}
		l := int(msg[off])
		switch {
		case l == 0:
			if end < 0 {
				end = off + 1
			}
			return strings.Join(labels, "."), end, nil
		case l&0xC0 == 0xC0: // pointer
			if off+1 >= len(msg) {
				return "", 0, errors.New("truncated pointer")
			}
			if end < 0 {
				end = off + 2
			}
			off = int(binary.BigEndian.Uint16(msg[off:]) & 0x3FFF)
		default:
			if off+1+l > len(msg) {
				return "", 0, errors.New("truncated label")
			}
			labels = append(labels, string(msg[off+1:off+1+l]))
			off += 1 + l
		}
	}
	return "", 0, errors.New("too many pointers")
}
