package rewrite

import (
	"strings"
	"testing"
)

func TestCommentSessionPaths(t *testing.T) {
	in := "[PHP]\nmemory_limit = 256M\nsession.gc_maxlifetime = 1440\nsession.save_path = \"/var/cpanel/php/sessions/ea-php74\"\n; session.save_path = \"/old\"\n"
	if got := SessionSavePaths(in); len(got) != 1 || got[0] != "/var/cpanel/php/sessions/ea-php74" {
		t.Fatalf("paths %v", got)
	}
	out, n := CommentSessionPaths(in, func(d string) bool { return strings.HasPrefix(d, "/var/cpanel/") })
	if n != 1 || !strings.Contains(out, "; session.save_path = \"/var/cpanel/php/sessions/ea-php74\" ; folder not on CP4") || !strings.Contains(out, "session.gc_maxlifetime = 1440\n") {
		t.Errorf("n = %d\n%s", n, out)
	}
	if _, n := CommentSessionPaths("session.save_path = \"2;/var/web/vd1/sessions\"\n", func(d string) bool { return d != "/var/web/vd1/sessions" }); n != 0 {
		t.Error("a folder that exists must stay")
	}
}
