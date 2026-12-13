package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// Notifications go out over ntfy (self-hosted by default). Everything is driven
// from the SQLite queue, so a restart or an unreachable ntfy never loses an event.

// enqueueDiffs compares the volumes a series had with the ones it has now and
// queues the interesting changes. The first scan of a series never notifies.
func (s *Server) enqueueDiffs(p *Payload, prev map[string]volumeState, hadHistory bool) {
	if !hadHistory || p == nil {
		return
	}
	if !s.store.DB().IsInvested(p.SeriesID) {
		return
	}

	today := todayISO()
	notify := func(b *Book, kind string) {
		if b.ASIN == "" {
			return
		}
		if s.store.DB().EnqueueNotification(p.SeriesID, b.ASIN, kind, p.SeriesName, b.Title, b.Sequence, b.ReleaseDate) {
			dbgNotify("queued %s for %q #%s (%s)", kind, b.Title, b.Sequence, b.ASIN)
		}
	}

	handle := func(b *Book) {
		old, existed := prev[b.ASIN]
		upcoming := b.ReleaseDate != "" && b.ReleaseDate > today
		switch {
		case !existed:
			if upcoming {
				notify(b, "new_upcoming")
			} else {
				notify(b, "new_release")
			}
		case old.ReleaseDate != b.ReleaseDate:
			if !upcoming && old.ReleaseDate != "" && old.ReleaseDate > today {
				notify(b, "release_day")
			} else {
				notify(b, "date_change")
			}
		case old.ReleaseDate != "" && old.ReleaseDate > today && !upcoming:
			notify(b, "release_day")
		}
	}

	for i := range p.Missing {
		handle(&p.Missing[i])
	}
	for i := range p.Upcoming {
		handle(&p.Upcoming[i])
	}
}

// flushNotifications delivers what is queued, honouring quiet hours and the cap.
func (s *Server) flushNotifications() {
	if !s.cfg.Notify || s.cfg.NtfyURL == "" || s.cfg.NtfyTopic == "" {
		return
	}
	if inQuietHours(s.cfg.QuietHours, time.Now()) {
		return
	}

	sentToday := s.store.DB().NotificationsSentSince(startOfDayUnix(time.Now()))
	budget := s.cfg.NotifyMaxPerDay - sentToday
	if budget <= 0 {
		return
	}

	pending := s.store.DB().PendingNotifications(s.cfg.NotifyMaxPerDay)
	if len(pending) > budget {
		pending = pending[:budget]
	}
	if len(pending) == 0 {
		return
	}

	// One message per series per flush, so a series with 5 new volumes is a single push.
	grouped := map[string][]Notification{}
	var order []string
	for _, n := range pending {
		if _, ok := grouped[n.SeriesID]; !ok {
			order = append(order, n.SeriesID)
		}
		grouped[n.SeriesID] = append(grouped[n.SeriesID], n)
	}

	for _, seriesID := range order {
		items := grouped[seriesID]
		title, body, click := composeMessage(items)
		err := s.pushNtfy(title, body, click)
		msg := ""
		if err != nil {
			msg = err.Error()
			notifyLog("push failed for %q: %v", title, err)
		} else {
			notifyLog("pushed %q", title)
		}
		for _, n := range items {
			s.store.DB().MarkNotificationSent(n.ID, msg)
		}
		if err != nil {
			break // ntfy is down; try again next cycle
		}
	}
}

func composeMessage(items []Notification) (title, body, click string) {
	seriesName := items[0].SeriesName
	if len(items) == 1 {
		n := items[0]
		title = describeKind(n.Kind) + ": " + n.Title
		body = seriesName
		if n.SeqLabel != "" {
			body += " #" + n.SeqLabel
		}
		if n.ReleaseDate != "" {
			body += "\n" + releaseLine(n)
		}
		return title, body, audibleClick(n.ASIN)
	}
	title = fmt.Sprintf("%d new volumes in %s", len(items), seriesName)
	var lines []string
	for _, n := range items {
		line := "- "
		if n.SeqLabel != "" {
			line += "#" + n.SeqLabel + " "
		}
		line += n.Title
		if n.ReleaseDate != "" {
			line += " (" + n.ReleaseDate + ")"
		}
		lines = append(lines, line)
	}
	return title, strings.Join(lines, "\n"), audibleClick(items[0].ASIN)
}

func describeKind(kind string) string {
	switch kind {
	case "new_release":
		return "New audiobook"
	case "new_upcoming":
		return "New pre-order"
	case "date_change":
		return "Release date changed"
	case "release_day":
		return "Out now"
	default:
		return "Update"
	}
}

func releaseLine(n Notification) string {
	if n.Kind == "date_change" || n.Kind == "new_upcoming" {
		return "Releases " + n.ReleaseDate
	}
	return "Released " + n.ReleaseDate
}

func audibleClick(asin string) string {
	return "https://" + audibleWWWHost + "/pd/" + asin + "?ipRedirectOverride=true"
}

// pushNtfy posts one message to the ntfy server.
func (s *Server) pushNtfy(title, body, click string) error {
	payload := map[string]any{
		"topic":    s.cfg.NtfyTopic,
		"title":    title,
		"message":  body,
		"priority": 3,
		"tags":     []string{"books"},
	}
	if click != "" {
		payload["click"] = click
	}
	raw, _ := json.Marshal(payload)

	url := strings.TrimRight(s.cfg.NtfyURL, "/")
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if s.cfg.NtfyToken != "" {
		req.Header.Set("Authorization", "Bearer "+s.cfg.NtfyToken)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode >= 300 {
		return fmt.Errorf("ntfy returned %d", resp.StatusCode)
	}
	return nil
}

// inQuietHours understands "23:00-07:00" (wrapping past midnight) or an empty value.
func inQuietHours(spec string, now time.Time) bool {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return false
	}
	parts := strings.SplitN(spec, "-", 2)
	if len(parts) != 2 {
		return false
	}
	from, ok1 := parseClock(parts[0])
	to, ok2 := parseClock(parts[1])
	if !ok1 || !ok2 {
		return false
	}
	cur := now.Hour()*60 + now.Minute()
	if from == to {
		return false
	}
	if from < to {
		return cur >= from && cur < to
	}
	return cur >= from || cur < to
}

func parseClock(s string) (int, bool) {
	var h, m int
	if _, err := fmt.Sscanf(strings.TrimSpace(s), "%d:%d", &h, &m); err != nil {
		return 0, false
	}
	if h < 0 || h > 23 || m < 0 || m > 59 {
		return 0, false
	}
	return h*60 + m, true
}

func startOfDayUnix(now time.Time) int64 {
	y, mo, d := now.Date()
	return time.Date(y, mo, d, 0, 0, 0, 0, now.Location()).Unix()
}
