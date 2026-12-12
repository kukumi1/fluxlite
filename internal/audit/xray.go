package audit

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// Xray, which 3x-ui and its kin run, writes each connection as one access log
// line naming the client, the destination, the inbound and outbound, and the
// user:
//
//	2026/12/12 04:14:31.344644 from 114.254.3.232:64145 accepted tcp:t2.gstatic.com:443 [inbound-443 >> direct] email: renyuanxing
//
// A UDP association prefixes the client with its carrying network ("from
// tcp:1.2.3.4:5"). "->" and ">>" both separate the inbound from the outbound;
// which one depends on whether a routing rule picked the outbound.
var xrayPattern = regexp.MustCompile(
	`^\d{4}/\d{2}/\d{2} \d{2}:\d{2}:\d{2}(?:\.\d+)? from (?:(?:tcp|udp):)?(\S+) accepted (tcp|udp):(\S+)(?: \[([^\]]*)\])?(?: email: (.+))?\s*$`)

// ParseXrayLine reads one xray access log line. Its timestamp is in the
// machine's local zone, which the line does not name, so the time is left
// for the reader to supply.
func ParseXrayLine(line string) (Conn, bool) {
	m := xrayPattern.FindStringSubmatch(line)
	if m == nil {
		return Conn{}, false
	}
	c := Conn{From: m[1], To: m[3], Packet: m[2] == "udp", User: strings.TrimSpace(m[5])}
	if route := m[4]; route != "" {
		in, out, ok := strings.Cut(route, " >> ")
		if !ok {
			in, out, _ = strings.Cut(route, " -> ")
		}
		c.Inbound, c.Outbound = strings.TrimSpace(in), strings.TrimSpace(out)
	}
	return c, true
}

// XrayConfig is what the audit needs from an xray process's configuration.
type XrayConfig struct {
	// Access is the access log: a path, "" for standard output, or "none".
	Access   string
	Inbounds []InboundDef
	// APITag is the outbound xray's own API is reached through. Panels poll
	// it for traffic every few seconds; those are not anyone's visits.
	APITag string
	// Blackholes are the outbounds that drop what is routed to them.
	Blackholes map[string]bool
}

// AccessLogged reports whether the config writes the access log at all.
func (c XrayConfig) AccessLogged() bool {
	return !strings.EqualFold(c.Access, "none")
}

type xrayDoc struct {
	Log *struct {
		Access *string `json:"access"`
	} `json:"log"`
	API *struct {
		Tag string `json:"tag"`
	} `json:"api"`
	Inbounds []struct {
		Tag      string          `json:"tag"`
		Protocol string          `json:"protocol"`
		Port     json.RawMessage `json:"port"`
	} `json:"inbounds"`
	Outbounds []struct {
		Tag      string `json:"tag"`
		Protocol string `json:"protocol"`
	} `json:"outbounds"`
}

// MergeXrayConfigs merges the files an xray process loads, in load order:
// inbounds and outbounds accumulate, and a later log or api section wins.
func MergeXrayConfigs(files []ConfigFile) (XrayConfig, error) {
	cfg := XrayConfig{Blackholes: map[string]bool{}}
	for _, f := range files {
		if len(bytes.TrimSpace(f.Data)) == 0 {
			continue
		}
		var doc xrayDoc
		if err := json.Unmarshal(f.Data, &doc); err != nil {
			return XrayConfig{}, fmt.Errorf("%s: %w", f.Path, err)
		}
		if doc.Log != nil && doc.Log.Access != nil {
			cfg.Access = *doc.Log.Access
		}
		if doc.API != nil && doc.API.Tag != "" {
			cfg.APITag = doc.API.Tag
		}
		for _, in := range doc.Inbounds {
			cfg.Inbounds = append(cfg.Inbounds, InboundDef{Tag: in.Tag, Type: in.Protocol, Port: xrayPort(in.Port)})
		}
		for _, out := range doc.Outbounds {
			if out.Protocol == "blackhole" && out.Tag != "" {
				cfg.Blackholes[out.Tag] = true
			}
		}
	}
	return cfg, nil
}

// xrayPort reads an inbound's port, which xray accepts as a number or as a
// string. A range or an environment reference has no single port: 0.
func xrayPort(raw json.RawMessage) int {
	var n int
	if json.Unmarshal(raw, &n) == nil {
		return n
	}
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return 0
	}
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil {
		return 0
	}
	return n
}
