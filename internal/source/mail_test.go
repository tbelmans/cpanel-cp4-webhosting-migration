package source

import (
	"os/exec"
	"reflect"
	"strings"
	"testing"
)

func TestParseMailboxes(t *testing.T) {
	out := strings.Join([]string{
		// Two domains; quota as string and number; one unlimited, one suspended.
		"pellens\t" + `{"apiversion":3,"result":{"status":1,"errors":null,"data":[` +
			`{"email":"info@pellens-ramen.be","domain":"pellens-ramen.be","diskquota":"40.00","_diskquota":"41943040","_diskused":"1048576","suspended_login":0},` +
			`{"email":"sales@pellens-ramen.be","domain":"pellens-ramen.be","diskquota":"unlimited","_diskquota":0,"_diskused":2097152,"suspended_login":1},` +
			`{"email":"jan@Ramen-Pellens.be","domain":"Ramen-Pellens.be","diskquota":"25.00","_diskquota":26214400,"_diskused":0,"suspended_login":"0"}]}}`,
		// No mailboxes.
		"wawjobs\t" + `{"result":{"status":1,"data":[]}}`,
		// Only the address is given.
		"old\t" + `{"result":{"status":"1","data":[{"email":"a@old.be","_diskquota":"1024"}]}}`,
		// The call failed, and one answered nothing.
		"broken\t" + `{"result":{"status":0,"errors":["no such user"],"data":null}}`,
		"empty\t",
		"",
	}, "\n")
	out = "#ips\t185.59.17.106 10.0.0.8 2a02:5b41::106 \n" + out
	if addrs := ParseServerAddrs(out); !reflect.DeepEqual(addrs, []string{"185.59.17.106", "10.0.0.8", "2a02:5b41::106"}) {
		t.Errorf("server addresses: %v", addrs)
	}
	got, failed := ParseMailboxes(out)
	want := map[string][]MailDomain{
		"pellens": {
			{Domain: "pellens-ramen.be", Mailboxes: 2, Suspended: 1, Unlimited: 1, QuotaBytes: 41943040, UsedBytes: 3145728},
			{Domain: "ramen-pellens.be", Mailboxes: 1, QuotaBytes: 26214400},
		},
		"wawjobs": {},
		"old":     {{Domain: "old.be", Mailboxes: 1, QuotaBytes: 1024}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
	if !reflect.DeepEqual(failed, []string{"broken", "empty"}) {
		t.Errorf("failed: %v", failed)
	}
}

func TestMailboxUsers(t *testing.T) {
	stdin, skipped := MailboxUsers([]string{"pellens", "wawjobs", "pellens", "x; rm -rf /", "", "swh48022"})
	if stdin != "pellens\nwawjobs\nswh48022\n" || len(skipped) != 2 {
		t.Errorf("stdin %q, skipped %v", stdin, skipped)
	}
}

// The command only does what it says with odd input: run against a fake uapi.
func TestMailboxesCommand(t *testing.T) {
	dir := t.TempDir()
	script := "#!/bin/sh\nfor a in \"$@\"; do case \"$a\" in --user=*) u=${a#--user=};; esac; done\nprintf '{\"result\":{\"status\":1,\\n\"data\":[],\"user\":\"%s\"}}\\n' \"$u\"\n"
	if err := exec.Command("sh", "-c", "cat > "+dir+"/uapi && chmod +x "+dir+"/uapi").Run(); err != nil {
		t.Skip(err)
	}
	cmd := exec.Command("sh", "-c", "cat > "+dir+"/uapi <<'EOS'\n"+script+"EOS\nchmod +x "+dir+"/uapi; PATH="+dir+":$PATH; "+MailboxesCommand)
	cmd.Stdin = strings.NewReader("alice\n\nbob\n")
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	first, rest, _ := strings.Cut(string(out), "\n")
	if !strings.HasPrefix(first, "#ips\t") {
		t.Errorf("first line: %q", first)
	}
	want := "alice\t" + `{"result":{"status":1,"data":[],"user":"alice"}}` + "\nbob\t" + `{"result":{"status":1,"data":[],"user":"bob"}}` + "\n"
	if rest != want {
		t.Errorf("got  %q\nwant %q", rest, want)
	}
	if got, failed := ParseMailboxes(string(out)); len(got) != 2 || len(failed) != 0 {
		t.Errorf("parsed %v, failed %v", got, failed)
	}
}
