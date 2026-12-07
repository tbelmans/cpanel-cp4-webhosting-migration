package source

import (
	"bufio"
	"encoding/base64"
	"encoding/hex"
	"regexp"
	"strconv"
	"strings"

	"github.com/xenius/cpanel-migration/internal/remote"
)

// The handover: what a mailbox keeps on cPanel outside its Maildir, read so
// it can go to the customer as files in one message in the new mailbox.
//
//   - Roundcube, per mailbox in ~/etc/<domain>/<local>.rcube.db (SQLite):
//     the address book with its groups, the identities with their
//     signatures, and the calendars of the calendar plugin's database
//     driver with their events.
//   - cpdavd, cPanel's CalDAV/CardDAV server, per mailbox under
//     ~/.caldav/<address>/: one folder per collection (calendar,
//     calendar-<uuid>, addressbook, addressbook-<uuid>) with one .ics or
//     .vcf file per item, and the collections' names in .metadata.
//
// Roundcube's carddav_* tables are a cache of cpdavd's address books and
// are not read. Everything under the home is the customer's: it is read as
// the account (runuser), the files are never followed through a symlink,
// and every text comes back hex or base64 encoded, so nothing in it can
// shape the output.

// handoverReader runs as the account: sh -c handoverReader name home addr...
const handoverReader = `home=$1; shift
tab=$(printf '\t')
for a in "$@"; do
  lp=${a%@*}; dom=${a#*@}
  printf '#box\t%s\n' "$a"
  db="$home/etc/$dom/$lp.rcube.db"
  if [ -f "$db" ] && [ ! -L "$db" ]; then
    for q in \
      "select '#rc-user', hex(coalesce(language, '')) from users limit 1" \
      "select '#rc-contact', contact_id, hex(vcard), hex(name), hex(email), hex(firstname), hex(surname) from contacts where del = 0" \
      "select '#rc-group', contactgroup_id, hex(name) from contactgroups where del = 0" \
      "select '#rc-member', m.contactgroup_id, m.contact_id from contactgroupmembers m join contactgroups g on g.contactgroup_id = m.contactgroup_id where g.del = 0" \
      "select '#rc-identity', standard, html_signature, hex(name), hex(email), hex(coalesce(organization, '')), hex(signature) from identities where del = 0" \
      "select '#rc-calendar', calendar_id, hex(name), hex(color) from calendars" \
      "select '#rc-event', event_id, calendar_id, recurrence_id, isexception, hex(uid), hex(instance), hex(created), hex(changed), sequence, hex(start), hex(end), hex(coalesce(recurrence, '')), hex(title), hex(description), hex(location), hex(categories), hex(url), all_day, coalesce(free_busy, 1), priority, sensitivity, hex(status), hex(coalesce(alarms, '')), hex(coalesce(attendees, '')) from events where recurrence_id = 0 or isexception = 1" \
      "select '#rc-attachments', count(*) from attachments"
    do
      sqlite3 -readonly -batch -noheader -separator "$tab" "$db" "$q" 2>/dev/null
    done
  fi
  dav="$home/.caldav/$a"
  if [ -d "$dav" ] && [ ! -L "$dav" ]; then
    if [ -f "$dav/.metadata" ] && [ ! -L "$dav/.metadata" ]; then
      printf '#dav-meta\t%s\n' "$(head -c 65536 "$dav/.metadata" | base64 | tr -d '\n')"
    fi
    for c in "$dav"/calendar* "$dav"/addressbook*; do
      [ -d "$c" ] && [ ! -L "$c" ] || continue
      n=${c##*/}
      for f in "$c"/*.ics "$c"/*.vcf; do
        [ -f "$f" ] && [ ! -L "$f" ] || continue
        if [ "$(wc -c < "$f")" -gt 2097152 ]; then printf '#dav-big\t%s\n' "$n"; continue; fi
        printf '#dav-item\t%s\t%s\n' "$n" "$(base64 < "$f" | tr -d '\n')"
      done
    done
  fi
done
`

// HandoverCommand reads the handover data of an account's mailboxes. It
// takes the addresses on stdin, one per line (HandoverInput), and prints
// the server's time zone (Roundcube stores event times in it) and, per
// mailbox, what ParseHandover reads. It only reads.
func HandoverCommand(user string) string {
	return `u=` + remote.Quote(user) + `
home=$(getent passwd "$u" | cut -d: -f6)
if [ -z "$home" ]; then echo "no home directory for $u" >&2; exit 3; fi
tz=$(/usr/local/cpanel/3rdparty/bin/php -r 'echo date_default_timezone_get();' 2>/dev/null)
[ -n "$tz" ] || tz=$(timedatectl show -p Timezone --value 2>/dev/null)
printf '#tz\t%s\n' "$tz"
set --
while IFS= read -r a; do
  case "$a" in ''|*[!A-Za-z0-9.@_+-]*|*@*@*) continue ;; esac
  set -- "$@" "$a"
done
[ $# -gt 0 ] || exit 0
runuser -u "$u" -- sh -c ` + remote.Quote(handoverReader) + ` cpmigrate-handover "$home" "$@"
`
}

// HandoverInput is the stdin of HandoverCommand: the valid addresses.
func HandoverInput(addresses []string) string {
	var b strings.Builder
	for _, a := range addresses {
		if ValidAddress(a) {
			b.WriteString(a + "\n")
		}
	}
	return b.String()
}

// RCContact is a contact of Roundcube's address book.
type RCContact struct {
	ID                                 int
	VCard, Name, Email, First, Surname string
}

// RCIdentity is a Roundcube identity (sender) with its signature.
type RCIdentity struct {
	Standard, HTML            bool
	Name, Email, Organization string
	Signature                 string
}

// RCCalendar is a calendar of Roundcube's calendar plugin.
type RCCalendar struct {
	ID          int
	Name, Color string
}

// RCEvent is an event row of the calendar plugin's database driver: a
// single event, the master of a recurring one, or an exception to it
// (RecurrenceID set, IsException). Start and End are in the server's time
// zone ("2006-01-02 15:04:05"), Created and Changed in UTC.
type RCEvent struct {
	ID, CalendarID, RecurrenceID int
	IsException                  bool
	UID, Instance                string
	Created, Changed             string
	Sequence                     int
	Start, End                   string
	Recurrence                   string
	Title, Description, Location string
	Categories, URL              string
	AllDay                       bool
	FreeBusy, Priority           int
	Sensitivity                  int
	Status                       string
	Alarms, Attendees            string
}

// HandoverBox is what one mailbox has outside its Maildir.
type HandoverBox struct {
	Address  string
	Language string // Roundcube's interface language of the mailbox, e.g. nl_NL
	Contacts []RCContact
	Groups   map[int]string // Roundcube contact groups by id
	Members  map[int][]int  // contact id → its group ids
	// Identities with their signatures.
	Identities []RCIdentity
	Calendars  []RCCalendar
	Events     []RCEvent
	// EventAttachments are files attached to calendar events; they stay
	// behind.
	EventAttachments int
	// DAVMeta is cpdavd's .metadata of the mailbox: the collections' names.
	DAVMeta string
	// DAVItems are the cpdavd items per collection folder (calendar…,
	// addressbook…), one .ics or .vcf text each.
	DAVItems map[string][]string
	// DAVTooBig counts items over 2 MB, left out.
	DAVTooBig int
}

// Handover is the output of HandoverCommand.
type Handover struct {
	TZ    string
	Boxes map[string]*HandoverBox
}

var davCollection = regexp.MustCompile(`^(calendar|addressbook)(-[A-Za-z0-9-]{1,64})?$`)

// ParseHandover reads the output of HandoverCommand. Lines it does not
// know, or that are malformed, are skipped.
func ParseHandover(out string) Handover {
	h := Handover{Boxes: map[string]*HandoverBox{}}
	var box *HandoverBox
	sc := bufio.NewScanner(strings.NewReader(out))
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	unhex := func(s string) string {
		b, err := hex.DecodeString(s)
		if err != nil {
			return ""
		}
		return string(b)
	}
	num := func(s string) int {
		n, _ := strconv.Atoi(strings.TrimSpace(s))
		return n
	}
	for sc.Scan() {
		f := strings.Split(strings.TrimRight(sc.Text(), "\r"), "\t")
		switch f[0] {
		case "#tz":
			if len(f) == 2 {
				h.TZ = strings.TrimSpace(f[1])
			}
			continue
		case "#box":
			box = nil
			if len(f) == 2 && ValidAddress(f[1]) {
				box = &HandoverBox{Address: f[1], Groups: map[int]string{}, Members: map[int][]int{}, DAVItems: map[string][]string{}}
				h.Boxes[f[1]] = box
			}
			continue
		}
		if box == nil {
			continue
		}
		switch {
		case f[0] == "#rc-user" && len(f) == 2:
			box.Language = unhex(f[1])
		case f[0] == "#rc-contact" && len(f) == 7:
			box.Contacts = append(box.Contacts, RCContact{ID: num(f[1]), VCard: unhex(f[2]), Name: unhex(f[3]), Email: unhex(f[4]), First: unhex(f[5]), Surname: unhex(f[6])})
		case f[0] == "#rc-group" && len(f) == 3:
			box.Groups[num(f[1])] = unhex(f[2])
		case f[0] == "#rc-member" && len(f) == 3:
			box.Members[num(f[2])] = append(box.Members[num(f[2])], num(f[1]))
		case f[0] == "#rc-identity" && len(f) == 7:
			box.Identities = append(box.Identities, RCIdentity{Standard: f[1] == "1", HTML: f[2] == "1", Name: unhex(f[3]), Email: unhex(f[4]), Organization: unhex(f[5]), Signature: unhex(f[6])})
		case f[0] == "#rc-calendar" && len(f) == 4:
			box.Calendars = append(box.Calendars, RCCalendar{ID: num(f[1]), Name: unhex(f[2]), Color: unhex(f[3])})
		case f[0] == "#rc-event" && len(f) == 25:
			box.Events = append(box.Events, RCEvent{
				ID: num(f[1]), CalendarID: num(f[2]), RecurrenceID: num(f[3]), IsException: f[4] == "1",
				UID: unhex(f[5]), Instance: unhex(f[6]), Created: unhex(f[7]), Changed: unhex(f[8]), Sequence: num(f[9]),
				Start: unhex(f[10]), End: unhex(f[11]), Recurrence: unhex(f[12]), Title: unhex(f[13]), Description: unhex(f[14]),
				Location: unhex(f[15]), Categories: unhex(f[16]), URL: unhex(f[17]), AllDay: f[18] == "1",
				FreeBusy: num(f[19]), Priority: num(f[20]), Sensitivity: num(f[21]), Status: unhex(f[22]),
				Alarms: unhex(f[23]), Attendees: unhex(f[24]),
			})
		case f[0] == "#rc-attachments" && len(f) == 2:
			box.EventAttachments = num(f[1])
		case f[0] == "#dav-meta" && len(f) == 2:
			if b, err := base64.StdEncoding.DecodeString(f[1]); err == nil {
				box.DAVMeta = string(b)
			}
		case f[0] == "#dav-item" && len(f) == 3 && davCollection.MatchString(f[1]):
			if b, err := base64.StdEncoding.DecodeString(f[2]); err == nil && len(b) > 0 {
				box.DAVItems[f[1]] = append(box.DAVItems[f[1]], string(b))
			}
		case f[0] == "#dav-big":
			box.DAVTooBig++
		}
	}
	return h
}

// DAVNames reads cpdavd's .metadata: the display name of each collection
// folder ("[calendar-…]" sections with "displayname …" lines).
func DAVNames(meta string) map[string]string {
	names := map[string]string{}
	section := ""
	for _, line := range strings.Split(meta, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			section = strings.TrimSuffix(strings.TrimPrefix(line, "["), "]")
			continue
		}
		if k, v, ok := strings.Cut(line, " "); ok && k == "displayname" && section != "" {
			names[section] = strings.TrimSpace(v)
		}
	}
	return names
}
