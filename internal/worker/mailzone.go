package worker

import (
	"context"
	"errors"
	"fmt"

	"github.com/xenius/cpanel-migration/internal/cp4"
	"github.com/xenius/cpanel-migration/internal/remote"
	"github.com/xenius/cpanel-migration/internal/source"
	"github.com/xenius/cpanel-migration/internal/store"
)

// mailZone is the zone a mail switch edits: CP4's for a domain on the
// Xenius nameservers, the one on the account's cPanel server for a domain
// on the cPanel servers' DNS cluster (MailSwitch.CPanelDNS). Records are in
// CP4's form either way, so planMailRecords and the snapshot work alike.
type mailZone interface {
	records(ctx context.Context) ([]cp4.Record, error)
	remove(ctx context.Context, r cp4.Record) error
	update(ctx context.Context, r cp4.Record) error
	create(ctx context.Context, r cp4.Record) error
}

// mailZoneOf is the zone the switch of sw edits.
func (w *Worker) mailZoneOf(ctx context.Context, src remote.Host, sw *store.MailSwitch) (mailZone, error) {
	if sw.CPanelDNS {
		return &cpanelHostZone{src: src, domain: sw.Domain}, nil
	}
	zone, sub, err := w.findZone(ctx, sw.Domain)
	if err != nil {
		return nil, err
	}
	if sub != "" {
		return nil, fmt.Errorf("%s is not a zone of its own in CP4", sw.Domain)
	}
	return &cp4Zone{c: w.cp4, id: zone.ID}, nil
}

type cp4Zone struct {
	c  *cp4.Client
	id int
}

func (z *cp4Zone) records(ctx context.Context) ([]cp4.Record, error) { return z.c.Records(ctx, z.id) }
func (z *cp4Zone) remove(ctx context.Context, r cp4.Record) error {
	return z.c.DeleteRecord(ctx, z.id, r.ID)
}
func (z *cp4Zone) update(ctx context.Context, r cp4.Record) error {
	return z.c.UpdateRecord(ctx, z.id, r)
}
func (z *cp4Zone) create(ctx context.Context, r cp4.Record) error {
	r.ID = 0
	return z.c.CreateRecord(ctx, z.id, r)
}

// cpanelHostZone edits a zone on a cPanel server. A record's ID is its line
// in the zone file as records() read it; lines move when a record before
// them goes, so remove and update look the record up again (by its
// content as it was read) in a fresh copy of the zone.
type cpanelHostZone struct {
	src    remote.Host
	domain string
	read   map[int]cp4.Record // by ID (line), as records() returned them
}

func (z *cpanelHostZone) dump(ctx context.Context) ([]source.ZoneRecord, error) {
	cmd, err := source.ZoneDumpCommand(z.domain)
	if err != nil {
		return nil, err
	}
	out, err := z.src.Run(ctx, cmd)
	if err != nil {
		return nil, err
	}
	return source.ParseZone(z.domain, out)
}

func toRecord(r source.ZoneRecord) cp4.Record {
	return cp4.Record{ID: r.Line, Type: r.Type, Name: r.Name, Content: r.Content, Priority: r.Priority, TTL: r.TTL}
}

func toZoneRecord(r cp4.Record) source.ZoneRecord {
	return source.ZoneRecord{Line: r.ID, Type: r.Type, Name: r.Name, Content: r.Content, Priority: r.Priority, TTL: r.TTL}
}

func (z *cpanelHostZone) records(ctx context.Context) ([]cp4.Record, error) {
	zr, err := z.dump(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]cp4.Record, 0, len(zr))
	z.read = map[int]cp4.Record{}
	for _, r := range zr {
		rec := toRecord(r)
		out = append(out, rec)
		z.read[rec.ID] = rec
	}
	return out, nil
}

var errRecordGone = errors.New("record no longer in the zone")

// lineOf is the current line of the record that reads like r.
func (z *cpanelHostZone) lineOf(ctx context.Context, r cp4.Record) (int, error) {
	zr, err := z.dump(ctx)
	if err != nil {
		return 0, err
	}
	for _, cur := range zr {
		if recordKey(toRecord(cur)) == recordKey(r) {
			return cur.Line, nil
		}
	}
	return 0, errRecordGone
}

func (z *cpanelHostZone) run(ctx context.Context, cmd string, err error) error {
	if err != nil {
		return err
	}
	out, err := z.src.Run(ctx, cmd)
	if err != nil {
		return err
	}
	return source.ParseZoneChange(out)
}

func (z *cpanelHostZone) remove(ctx context.Context, r cp4.Record) error {
	line, err := z.lineOf(ctx, r)
	if errors.Is(err, errRecordGone) {
		return nil // gone already: what remove wants
	} else if err != nil {
		return err
	}
	cmd, err := source.ZoneRemoveCommand(z.domain, line)
	return z.run(ctx, cmd, err)
}

func (z *cpanelHostZone) update(ctx context.Context, r cp4.Record) error {
	orig, ok := z.read[r.ID]
	if !ok {
		return fmt.Errorf("update of a record not read from the zone")
	}
	line, err := z.lineOf(ctx, orig)
	if err != nil {
		return err
	}
	if r.TTL == 0 {
		r.TTL = orig.TTL
	}
	cmd, err := source.ZoneEditCommand(z.domain, line, toZoneRecord(r))
	return z.run(ctx, cmd, err)
}

func (z *cpanelHostZone) create(ctx context.Context, r cp4.Record) error {
	cmd, err := source.ZoneAddCommand(z.domain, toZoneRecord(r))
	return z.run(ctx, cmd, err)
}
