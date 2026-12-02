package source

import (
	"encoding/json"
	"errors"
	"strconv"
	"strings"
)

// AccountsDiskCommand lists every account of a WHM server with its disk
// quota and what it uses. It only reads.
const AccountsDiskCommand = "whmapi1 --output=json listaccts want=user,disklimit,diskused"

// DiskUsage is one account's disk quota and use, as WHM counts them: the
// whole account, so website files, databases and mail together.
type DiskUsage struct {
	QuotaBytes int64
	Unlimited  bool // no quota; QuotaBytes is 0
	UsedBytes  int64
}

// size reads a WHM size such as "3000M", "12G", "512K" or a bare number of
// megabytes. ok is false for "unlimited" and anything else.
func size(v any) (bytes int64, ok bool) {
	var s string
	switch x := v.(type) {
	case string:
		s = strings.TrimSpace(x)
	case float64:
		return int64(x * (1 << 20)), true
	default:
		return 0, false
	}
	mult := float64(1 << 20) // WHM's default unit
	if n := len(s); n > 0 {
		switch s[n-1] {
		case 'K', 'k':
			mult, s = 1<<10, s[:n-1]
		case 'M', 'm':
			s = s[:n-1]
		case 'G', 'g':
			mult, s = 1<<30, s[:n-1]
		case 'T', 't':
			mult, s = 1<<40, s[:n-1]
		}
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || f < 0 {
		return 0, false
	}
	return int64(f * mult), true
}

// ParseAccountsDisk reads the output of AccountsDiskCommand: per cPanel
// user its quota and use.
func ParseAccountsDisk(out string) (map[string]DiskUsage, error) {
	var resp struct {
		Metadata struct {
			Result any    `json:"result"`
			Reason string `json:"reason"`
		} `json:"metadata"`
		Data struct {
			Acct []map[string]any `json:"acct"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(out), &resp); err != nil {
		return nil, errors.New("the server's answer is not JSON")
	}
	if !truthy(resp.Metadata.Result) {
		return nil, errors.New("WHM refused the account list: " + strings.TrimSpace(resp.Metadata.Reason))
	}
	byUser := make(map[string]DiskUsage, len(resp.Data.Acct))
	for _, a := range resp.Data.Acct {
		user, _ := a["user"].(string)
		if user == "" {
			continue
		}
		var u DiskUsage
		if q, ok := size(a["disklimit"]); ok && q > 0 {
			u.QuotaBytes = q
		} else {
			u.Unlimited = true
		}
		u.UsedBytes, _ = size(a["diskused"])
		byUser[user] = u
	}
	return byUser, nil
}
