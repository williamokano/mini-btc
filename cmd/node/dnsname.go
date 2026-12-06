package main

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"strings"
	"time"
)

// ptrLookup faz uma consulta DNS PTR direta a um servidor (sem passar pelo
// /etc/hosts, que no container aponta o próprio IP para o ID do container).
func ptrLookup(server, ip string) (string, error) {
	parts := strings.Split(ip, ".")
	if len(parts) != 4 {
		return "", errors.New("só IPv4")
	}
	name := fmt.Sprintf("%s.%s.%s.%s.in-addr.arpa", parts[3], parts[2], parts[1], parts[0])
	q := []byte{0x13, 0x37, 0x01, 0x00, 0, 1, 0, 0, 0, 0, 0, 0} // id, RD, 1 pergunta
	for _, l := range strings.Split(name, ".") {
		q = append(q, byte(len(l)))
		q = append(q, l...)
	}
	q = append(q, 0, 0, 12, 0, 1) // tipo PTR, classe IN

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
		return "", errors.New("sem resposta")
	}
	off := len(q) // a resposta repete a pergunta
	if _, off, err = readName(msg, off); err != nil {
		return "", err
	}
	if off+10 > len(msg) {
		return "", errors.New("resposta curta")
	}
	off += 10 // tipo, classe, ttl, tamanho
	host, _, err := readName(msg, off)
	return host, err
}

// readName decodifica um nome DNS (com ponteiros de compressão).
func readName(msg []byte, off int) (string, int, error) {
	var labels []string
	end := -1
	for hops := 0; hops < 20; hops++ {
		if off >= len(msg) {
			return "", 0, errors.New("nome truncado")
		}
		l := int(msg[off])
		switch {
		case l == 0:
			if end < 0 {
				end = off + 1
			}
			return strings.Join(labels, "."), end, nil
		case l&0xC0 == 0xC0: // ponteiro
			if off+1 >= len(msg) {
				return "", 0, errors.New("ponteiro truncado")
			}
			if end < 0 {
				end = off + 2
			}
			off = int(binary.BigEndian.Uint16(msg[off:]) & 0x3FFF)
		default:
			if off+1+l > len(msg) {
				return "", 0, errors.New("rótulo truncado")
			}
			labels = append(labels, string(msg[off+1:off+1+l]))
			off += 1 + l
		}
	}
	return "", 0, errors.New("ponteiros demais")
}
