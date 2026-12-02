// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package main

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"time"

	"github.com/confighub/sdk/core/cubapi"
	goclientnew "github.com/confighub/sdk/core/openapi/goclient-new"
	"github.com/spf13/cobra"
)

var auditTailCmd = &cobra.Command{
	Use:   "tail",
	Short: "Print audit events as they are recorded",
	Long: getCommandHelp(`Print the audit events of the organization as they are recorded, one line each,
until interrupted. It starts with the events recorded from now on.

An event's OccurredAt is when the transaction of the write it records started, and the event is
seen only once that transaction commits. So each poll looks again over the minute before the
server's time at the last poll, and prints only the events not printed yet. The event of a write
whose transaction took longer than that minute is not printed.

Examples:
`+"```"+`
  # Follow every audit event
  cub audit tail

  # Follow the refused writes
  cub audit tail --where "Outcome = 'Denied'"
`+"```"+`
`, ""),
	Args: cobra.NoArgs,
	RunE: auditTailCmdRun,
}

const (
	// auditTailInterval is how often tail asks for new events.
	auditTailInterval = 2 * time.Second
	// auditTailLookBack is how far behind the server's time at the last poll each poll looks
	// again, for events recorded earlier that committed later.
	auditTailLookBack = time.Minute
)

func init() {
	enableWhereFlag(auditTailCmd)
	auditCmd.AddCommand(auditTailCmd)
}

func auditTailCmdRun(cmd *cobra.Command, args []string) error {
	// The window of each poll is measured on the server's clock, not this machine's, which may
	// differ from it; the first answer says where that clock is.
	_, serverTime, err := listAuditEventsAt(cubapi.NewWhere(""), cubapi.ListOpts{Limit: 1})
	if err != nil {
		return err
	}
	tail := newAuditTail(serverTime)
	for {
		auditEvents, serverTime, err := listAuditEventsAt(tail.where(cubapi.NewWhere(where)), cubapi.ListOpts{
			OrderBy: "OccurredAt",
		})
		if err != nil {
			return err
		}
		tail.print(os.Stdout, auditEvents, serverTime)
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(auditTailInterval):
		}
	}
}

// listAuditEventsAt lists the audit events that match where, as cubapi.ListAuditEvents does, and
// returns with them the server's time when it answered, from the response's Date header.
func listAuditEventsAt(where cubapi.Where, opts cubapi.ListOpts) ([]*goclientnew.ExtendedAuditEvent, time.Time, error) {
	if err := where.Err(); err != nil {
		return nil, time.Time{}, err
	}
	params := &goclientnew.ListAuditEventsParams{}
	if where.String() != "" {
		params.Where = new(where.String())
	}
	if opts.OrderBy != "" {
		params.OrderBy = new(opts.OrderBy)
	}
	var serverTime time.Time
	auditEvents, err := cubapi.ReadPages(opts, func(limit *int, token *string) (*http.Response, *[]goclientnew.ExtendedAuditEvent, error) {
		params.Limit, params.Continue = limit, token
		res, err := cubClient.API.ListAuditEventsWithResponse(ctx, params)
		if cubapi.IsAPIError(err, res) {
			return nil, nil, cubapi.InterpretErrorGeneric(err, res)
		}
		serverTime, err = http.ParseTime(res.HTTPResponse.Header.Get("Date"))
		if err != nil {
			return nil, nil, fmt.Errorf("the server's answer has no Date header to say the server's time: %w", err)
		}
		return res.HTTPResponse, res.JSON200, nil
	})
	return auditEvents, serverTime, err
}

// auditTail is what tail has printed: the events of the look-back window, by ID, so that a poll
// prints each event once. since is the server's time at the last poll, or when tail started, and
// primed says whether the first poll, whose events were recorded before tail started, is done.
type auditTail struct {
	since   time.Time
	primed  bool
	printed map[goclientnew.UUID]time.Time
}

func newAuditTail(serverTime time.Time) *auditTail {
	return &auditTail{since: serverTime, printed: map[goclientnew.UUID]time.Time{}}
}

// where is the poll's filter: the caller's, and the events of the look-back window behind the
// server's time at the last poll. The window is the same length however long nothing matches.
func (tail *auditTail) where(where cubapi.Where) cubapi.Where {
	from := tail.since.Add(-auditTailLookBack)
	return where.And(fmt.Sprintf("OccurredAt >= '%s'", from.UTC().Format(time.RFC3339Nano)))
}

// print writes each event not printed yet, oldest first, moves the window up to serverTime, the
// server's time at this poll, and forgets the events that have left it. The events of the first
// poll were recorded before tail started: they are marked as printed without being printed, so that
// where tail starts is decided by the server's clock, not this machine's.
func (tail *auditTail) print(out io.Writer, auditEvents []*goclientnew.ExtendedAuditEvent, serverTime time.Time) {
	for _, extendedAuditEvent := range auditEvents {
		auditEvent := extendedAuditEvent.AuditEvent
		if auditEvent == nil {
			continue
		}
		if _, seen := tail.printed[auditEvent.AuditEventID]; seen {
			continue
		}
		tail.printed[auditEvent.AuditEventID] = auditEvent.OccurredAt
		if !tail.primed {
			continue
		}
		fmt.Fprintf(out, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
			auditEvent.OccurredAt.Format(time.RFC3339Nano), auditEvent.Origin, auditEvent.Action,
			auditEvent.SubjectEntityType, auditEvent.SubjectSlug, auditEvent.Outcome,
			uuidPtrString(auditEvent.UserID), auditEvent.AuditEventID.String())
	}
	tail.primed = true
	if serverTime.After(tail.since) {
		tail.since = serverTime
	}
	cutoff := tail.since.Add(-auditTailLookBack)
	for id, occurredAt := range tail.printed {
		if occurredAt.Before(cutoff) {
			delete(tail.printed, id)
		}
	}
}
