package worker

import (
	"context"
	"strings"

	"github.com/xenius/cpanel-migration/internal/remote"
	"github.com/xenius/cpanel-migration/internal/rewrite"
	"github.com/xenius/cpanel-migration/internal/store"
)

// fixSessionPaths comments out session.save_path in the copied .user.ini
// and php.ini files when its folder does not exist on CP4. cPanel's
// MultiPHP INI Editor writes /var/cpanel/php/sessions/ea-phpNN there; on
// CP4 PHP cannot save a session and logins do not stick. Written in place
// (a .pre-migration copy of a .user.ini could be served as text); the old
// line stays as a comment. Run again, it finds nothing left to change.
func (w *Worker) fixSessionPaths(ctx context.Context, job *store.Job, dst remote.Host, lg *jobLog) error {
	t := &job.Target
	out, err := dst.Run(ctx, "find "+remote.Quote(t.TargetHome)+` -maxdepth 6 \( -name logs -o -name restored_data -o -name node_modules -o -name .git \) -prune -o -type f \( -name .user.ini -o -name php.ini \) -print 2>/dev/null | xargs -r grep -lE '^\s*session\.save_path\s*=' 2>/dev/null || true`)
	if err != nil {
		lg.Warn("looking for session.save_path: %v", err)
		return nil
	}
	for _, p := range strings.Fields(out) {
		if strings.ContainsAny(p, "'\"`$\\") {
			continue
		}
		content, err := dst.Run(ctx, "cat "+remote.Quote(p))
		if err != nil {
			continue
		}
		missing := map[string]bool{}
		for _, d := range rewrite.SessionSavePaths(content) {
			if _, err := dst.Run(ctx, "test -d "+remote.Quote(d)); err != nil {
				missing[d] = true
			}
		}
		next, n := rewrite.CommentSessionPaths(content, func(d string) bool { return missing[d] })
		if n == 0 {
			continue
		}
		if _, err := dst.RunInput(ctx, "cat > "+remote.Quote(p+".tmp")+" && mv "+remote.Quote(p+".tmp")+" "+remote.Quote(p), strings.NewReader(next)); err != nil {
			return fail(store.CodeData, "write %s: %v", p, err)
		}
		lg.Info("%s: session.save_path names a folder CP4 does not have: commented out, sessions go to CP4's own folder", strings.TrimPrefix(p, t.TargetHome+"/"))
	}
	return nil
}
