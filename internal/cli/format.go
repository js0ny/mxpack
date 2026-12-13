package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/js0ny/mxpack/internal/lockfile"
	mxsync "github.com/js0ny/mxpack/internal/sync"
	"github.com/js0ny/mxpack/internal/validate"
)

func writeJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func writeValidateText(w io.Writer, res *validate.Result) {
	for _, iss := range res.Issues {
		loc := iss.Path
		if iss.Field != "" {
			loc = fmt.Sprintf("%s (%s)", iss.Path, iss.Field)
		}
		_, _ = fmt.Fprintf(w, "[%s] %s: %s\n", strings.ToUpper(string(iss.Severity)), loc, iss.Message)
	}
}

func writePlanText(w io.Writer, p *mxsync.PlanResult) {
	if len(p.Uploads) > 0 {
		_, _ = fmt.Fprintf(w, "Media uploads (%d file(s), %d bytes):\n", len(p.Uploads), p.TotalUploadBytes)
		for _, u := range p.Uploads {
			_, _ = fmt.Fprintf(w, "  + %s (%s, %dx%d, %d bytes)\n", u.Path, u.MIMEType, u.Width, u.Height, u.Size)
		}
	}

	creates, updates, deletes, unmanaged := 0, 0, 0, 0
	for _, r := range p.Rooms {
		var roomLines []string
		for _, ch := range r.Changes {
			switch ch.Action {
			case mxsync.ActionCreate:
				creates++
				roomLines = append(roomLines, fmt.Sprintf("  + [%s] state_key=%q (+%d images)", ch.EventType, ch.StateKey, len(ch.AddedImages)))
			case mxsync.ActionUpdate:
				updates++
				var parts []string
				if ch.PackMetaChanged {
					parts = append(parts, "meta")
				}
				if len(ch.AddedImages) > 0 {
					parts = append(parts, fmt.Sprintf("+%d", len(ch.AddedImages)))
				}
				if len(ch.UpdatedImages) > 0 {
					parts = append(parts, fmt.Sprintf("~%d", len(ch.UpdatedImages)))
				}
				if len(ch.RemovedImages) > 0 {
					parts = append(parts, fmt.Sprintf("-%d", len(ch.RemovedImages)))
				}
				roomLines = append(roomLines, fmt.Sprintf("  ~ [%s] state_key=%q (%s)", ch.EventType, ch.StateKey, strings.Join(parts, ", ")))
			case mxsync.ActionDelete:
				deletes++
				reason := ""
				if ch.Reason != "" {
					reason = " — " + ch.Reason
				}
				roomLines = append(roomLines, fmt.Sprintf("  - [%s] state_key=%q%s", ch.EventType, ch.StateKey, reason))
			case mxsync.ActionUnmanaged:
				unmanaged++
				roomLines = append(roomLines, fmt.Sprintf("  ? [%s] state_key=%q — %s", ch.EventType, ch.StateKey, ch.Reason))
			}
		}
		if len(roomLines) > 0 {
			_, _ = fmt.Fprintf(w, "Room %s (%s, schema=%s):\n", r.RoomName, r.RoomID, r.Schema)
			for _, line := range roomLines {
				_, _ = fmt.Fprintln(w, line)
			}
		}
	}

	if !p.HasChanges() && unmanaged == 0 {
		_, _ = fmt.Fprintln(w, "No changes.")
		return
	}
	_, _ = fmt.Fprintf(w, "Plan: %d upload, %d create, %d update, %d delete", len(p.Uploads), creates, updates, deletes)
	if unmanaged > 0 {
		_, _ = fmt.Fprintf(w, " (%d unmanaged ignored)", unmanaged)
	}
	_, _ = fmt.Fprintln(w)
}

func writeApplyText(w io.Writer, res *mxsync.ApplyResult) {
	if res.DryRun {
		writePlanText(w, res.Plan)
		return
	}
	if !res.Plan.HasChanges() && len(res.PrunedLockItems) == 0 {
		_, _ = fmt.Fprintln(w, "No changes.")
		return
	}
	_, _ = fmt.Fprintf(w, "Applied: %d uploaded, %d written, %d deleted", res.UploadedMedia, res.AppliedEvents, res.DeletedEvents)
	if len(res.PrunedLockItems) > 0 {
		_, _ = fmt.Fprintf(w, ", %d lock entries pruned", len(res.PrunedLockItems))
	}
	_, _ = fmt.Fprintln(w)
}

func writePullText(w io.Writer, res *mxsync.PullResult) {
	for _, p := range res.Packs {
		_, _ = fmt.Fprintf(w, "Pulled [%s] state_key=%q -> %s (%d images)\n", p.EventType, p.StateKey, p.Dir, p.Images)
		for _, warn := range p.Warnings {
			_, _ = fmt.Fprintf(w, "  warning: %s\n", warn)
		}
	}
	if res.CreatedConfig != "" {
		_, _ = fmt.Fprintf(w, "Created %s\n", res.CreatedConfig)
	}
	if len(res.Packs) == 0 {
		_, _ = fmt.Fprintln(w, "No image packs found in room.")
	}
}

func writeLockPruneText(w io.Writer, pruned []lockfile.PrunedEntry) {
	if len(pruned) == 0 {
		_, _ = fmt.Fprintln(w, "No unused lock entries.")
		return
	}
	for _, item := range pruned {
		_, _ = fmt.Fprintf(w, "  - [%s] %s (%s)\n", item.Homeserver, item.SHA256, item.MXCURL)
	}
	_, _ = fmt.Fprintf(w, "Pruned %d lock entry(ies).\n", len(pruned))
}
