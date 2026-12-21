package source

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/xenius/cpanel-migration/internal/remote"
)

// A domain delegated to the cPanel servers' DNS cluster is served from its
// zone on the account's cPanel server. These commands read and change that
// zone record by record (whmapi1 on the command line takes no repeated
// parameter, so mass_edit_dns_zone cannot remove more than one line).

// ZoneRecord is one record of a cPanel zone in the form of a CP4 record:
// Name relative to the zone ("" for the apex), Content as CP4 writes it
// (a host with a trailing dot; an SRV as "priority weight port target."),
// Priority for an MX. Line is its line in the zone file, which changes when
// a record before it is removed.
type ZoneRecord struct {
	Line     int
	Type     string
	Name     string
	Content  string
	Priority int
	TTL      int
}

// ZoneDumpCommand reads a zone. It only reads.
func ZoneDumpCommand(domain string) (string, error) {
	if !ValidDomain(domain) {
		return "", fmt.Errorf("invalid domain %q", domain)
	}
	return "whmapi1 --output=json dumpzone domain=" + remote.Quote(domain), nil
}

// ParseZone reads the answer of ZoneDumpCommand: the zone's A, AAAA,
// CNAME, MX, TXT and SRV records.
func ParseZone(domain, out string) ([]ZoneRecord, error) {
	var resp struct {
		Metadata struct {
			Result int    `json:"result"`
			Reason string `json:"reason"`
		} `json:"metadata"`
		Data struct {
			Zone []struct {
				Record []map[string]any `json:"record"`
			} `json:"zone"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(out), &resp); err != nil {
		return nil, fmt.Errorf("dumpzone %s: %w", domain, err)
	}
	if resp.Metadata.Result != 1 || len(resp.Data.Zone) == 0 {
		return nil, fmt.Errorf("dumpzone %s: %s", domain, resp.Metadata.Reason)
	}
	apex := strings.ToLower(strings.TrimSuffix(domain, ".")) + "."
	str := func(m map[string]any, k string) string { s, _ := m[k].(string); return s }
	num := func(m map[string]any, k string) int {
		switch v := m[k].(type) {
		case float64:
			return int(v)
		case string:
			n, _ := strconv.Atoi(v)
			return n
		}
		return 0
	}
	var out2 []ZoneRecord
	for _, m := range resp.Data.Zone[0].Record {
		fq := strings.ToLower(str(m, "name"))
		name := ""
		switch {
		case fq == apex:
		case strings.HasSuffix(fq, "."+apex):
			name = strings.TrimSuffix(fq, "."+apex)
		default:
			continue
		}
		r := ZoneRecord{Line: num(m, "Line"), Type: str(m, "type"), Name: name, TTL: num(m, "ttl")}
		switch r.Type {
		case "A", "AAAA":
			r.Content = str(m, "address")
		case "CNAME":
			r.Content = dotted(str(m, "cname"))
		case "MX":
			r.Content, r.Priority = dotted(str(m, "exchange")), num(m, "preference")
		case "TXT":
			r.Content = str(m, "txtdata")
		case "SRV":
			r.Content = fmt.Sprintf("%d %d %d %s", num(m, "priority"), num(m, "weight"), num(m, "port"), dotted(str(m, "target")))
		default:
			continue
		}
		out2 = append(out2, r)
	}
	return out2, nil
}

func dotted(h string) string {
	if h == "" {
		return h
	}
	return strings.TrimSuffix(h, ".") + "."
}

// zoneRecordArgs are the whmapi1 arguments that describe r (name, type,
// TTL and its data), each quoted.
func zoneRecordArgs(domain string, r ZoneRecord) (string, error) {
	fq := domain + "."
	if r.Name != "" {
		fq = r.Name + "." + domain + "."
	}
	ttl := r.TTL
	if ttl <= 0 {
		ttl = 300
	}
	args := []string{"name=" + remote.Quote(fq), "class=IN", "ttl=" + strconv.Itoa(ttl), "type=" + remote.Quote(r.Type)}
	switch r.Type {
	case "A", "AAAA":
		args = append(args, "address="+remote.Quote(r.Content))
	case "CNAME":
		args = append(args, "cname="+remote.Quote(strings.TrimSuffix(r.Content, ".")))
	case "MX":
		args = append(args, "preference="+strconv.Itoa(r.Priority), "exchange="+remote.Quote(strings.TrimSuffix(r.Content, ".")))
	case "TXT":
		args = append(args, "txtdata="+remote.Quote(strings.Trim(r.Content, `"`)))
	case "SRV":
		f := strings.Fields(r.Content)
		if len(f) != 4 {
			return "", fmt.Errorf("SRV record %q: want priority weight port target", r.Content)
		}
		for _, n := range f[:3] {
			if _, err := strconv.Atoi(n); err != nil {
				return "", fmt.Errorf("SRV record %q: %q is no number", r.Content, n)
			}
		}
		args = append(args, "priority="+f[0], "weight="+f[1], "port="+f[2], "target="+remote.Quote(strings.TrimSuffix(f[3], ".")))
	default:
		return "", fmt.Errorf("record type %q is not handled", r.Type)
	}
	return strings.Join(args, " "), nil
}

// ZoneAddCommand adds r to the zone.
func ZoneAddCommand(domain string, r ZoneRecord) (string, error) {
	if !ValidDomain(domain) {
		return "", fmt.Errorf("invalid domain %q", domain)
	}
	a, err := zoneRecordArgs(domain, r)
	if err != nil {
		return "", err
	}
	return "whmapi1 --output=json addzonerecord domain=" + remote.Quote(domain) + " " + a, nil
}

// ZoneEditCommand replaces the record on line with r.
func ZoneEditCommand(domain string, line int, r ZoneRecord) (string, error) {
	if !ValidDomain(domain) || line <= 0 {
		return "", fmt.Errorf("invalid domain %q or line %d", domain, line)
	}
	a, err := zoneRecordArgs(domain, r)
	if err != nil {
		return "", err
	}
	return "whmapi1 --output=json editzonerecord domain=" + remote.Quote(domain) + " line=" + strconv.Itoa(line) + " " + a, nil
}

// ZoneRemoveCommand removes the record on line.
func ZoneRemoveCommand(domain string, line int) (string, error) {
	if !ValidDomain(domain) || line <= 0 {
		return "", fmt.Errorf("invalid domain %q or line %d", domain, line)
	}
	return "whmapi1 --output=json removezonerecord zone=" + remote.Quote(domain) + " line=" + strconv.Itoa(line), nil
}

// ParseZoneChange reads the answer of ZoneAddCommand, ZoneEditCommand or
// ZoneRemoveCommand: nil when it worked.
func ParseZoneChange(out string) error {
	var resp struct {
		Metadata struct {
			Result int    `json:"result"`
			Reason string `json:"reason"`
		} `json:"metadata"`
	}
	if err := json.Unmarshal([]byte(out), &resp); err != nil {
		return fmt.Errorf("unreadable answer: %w", err)
	}
	if resp.Metadata.Result != 1 {
		return fmt.Errorf("%s", resp.Metadata.Reason)
	}
	return nil
}
