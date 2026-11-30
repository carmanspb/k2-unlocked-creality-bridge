package main

import (
	"errors"
	"net"

	"golang.org/x/net/dns/dnsmessage"
)

var lanDNSService = dnsmessage.MustNewName("_services._dns-sd._udp.local.")

func (l *lanService) startDiscovery() (func(), error) {
	if !l.cfg.LAN.Discovery {
		return func() {}, nil
	}
	ip := net.ParseIP(l.cfg.LAN.Bind)
	interfaces, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	for _, iface := range interfaces {
		if iface.Flags&net.FlagMulticast == 0 || iface.Flags&net.FlagUp == 0 {
			continue
		}
		addresses, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addresses {
			network, ok := addr.(*net.IPNet)
			if !ok || !ip.Equal(network.IP) {
				continue
			}
			group := &net.UDPAddr{IP: net.IPv4(224, 0, 0, 251), Port: 5353}
			conn, err := net.ListenMulticastUDP("udp4", &iface, group)
			if err != nil {
				return nil, err
			}
			replyConn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: ip})
			if err != nil {
				conn.Close()
				return nil, err
			}
			go serveLANDiscovery(conn, replyConn)
			return func() { conn.Close(); replyConn.Close() }, nil
		}
	}
	return nil, errors.New("LAN discovery requires a multicast interface with the configured bind address")
}

func serveLANDiscovery(conn, replyConn *net.UDPConn) {
	buf := make([]byte, 1500)
	for {
		n, source, err := conn.ReadFromUDP(buf)
		if err != nil {
			return
		}
		if reply, ok := lanDiscoveryReply(buf[:n]); ok {
			_, _ = replyConn.WriteToUDP(reply, source)
		}
	}
}

func lanDiscoveryReply(packet []byte) ([]byte, bool) {
	var query dnsmessage.Message
	if query.Unpack(packet) != nil || query.Response {
		return nil, false
	}
	for _, question := range query.Questions {
		if question.Name != lanDNSService || question.Type != dnsmessage.TypePTR {
			continue
		}
		reply := dnsmessage.Message{
			Header:    dnsmessage.Header{ID: query.ID, Response: true, Authoritative: true},
			Questions: []dnsmessage.Question{question},
			Answers: []dnsmessage.Resource{{
				Header: dnsmessage.ResourceHeader{Name: lanDNSService, Class: dnsmessage.ClassINET, TTL: 10},
				Body:   &dnsmessage.PTRResource{PTR: dnsmessage.MustNewName("_creality._tcp.local.")},
			}},
		}
		data, err := reply.Pack()
		return data, err == nil
	}
	return nil, false
}
