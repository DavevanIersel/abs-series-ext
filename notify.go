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
	notify := func(b *Book, kind, detail string) {
		if b.ASIN == "" {
			return
		}
		if s.store.DB().EnqueueNotification(p.SeriesID, b.ASIN, kind, p.SeriesName, b.Title, b.Sequence, b.ReleaseDate, detail) {
			dbgNotify("queued %s for %q #%s (%s)", kind, b.Title, b.Sequence, b.ASIN)
		}
	}

	handle := func(b *Book) {
		old, existed := prev[b.ASIN]
		upcoming := b.ReleaseDate != "" && b.ReleaseDate > today
		switch {
		case !existed:
			if upcoming {
				notify(b, "new_upcoming", "")
			} else {
				notify(b, "new_release", "")
			}
		case old.ReleaseDate != b.ReleaseDate:
			if !upcoming && old.ReleaseDate != "" && old.ReleaseDate > today {
				notify(b, "release_day", "")
			} else {
				notify(b, "date_change", old.ReleaseDate)
			}
		case old.ReleaseDate != "" && old.ReleaseDate > today && !upcoming:
			notify(b, "release_day", "")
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
// One push per volume; a series that gained 3+ volumes in the same flush is
// summarised instead, so a backfill cannot turn into a dozen notifications.
func (s *Server) flushNotifications() {
	if !s.cfg.Notify || s.cfg.NtfyURL == "" || s.cfg.NtfyTopic == "" {
		return
	}
	// A manual refresh and the worker tick can flush at the same time; without this
	// both would read the same pending rows and deliver them twice.
	if !s.notifyMu.TryLock() {
		return
	}
	defer s.notifyMu.Unlock()
	if inQuietHours(s.cfg.QuietHours, time.Now()) {
		return
	}

	sentToday := s.store.DB().NotificationsSentSince(startOfDayUnix(time.Now()))
	budget := s.cfg.NotifyMaxPerDay - sentToday
	if budget <= 0 {
		return
	}

	pending := s.store.DB().PendingNotifications(s.cfg.NotifyMaxPerDay)
	if len(pending) == 0 {
		return
	}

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
		batches := [][]Notification{}
		if len(items) >= notifyBatchThreshold {
			batches = append(batches, items)
		} else {
			for i := range items {
				batches = append(batches, items[i:i+1])
			}
		}

		for _, batch := range batches {
			if budget <= 0 {
				notifyLog("daily cap reached, %d notification(s) stay queued", len(items))
				return
			}
			msg := s.composeMessage(batch)
			err := s.pushNtfy(msg)
			errMsg := ""
			if err != nil {
				errMsg = err.Error()
				notifyLog("push failed for %q: %v", msg.Title, err)
			} else {
				notifyLog("pushed %q", msg.Title)
				budget--
			}
			for _, n := range batch {
				s.store.DB().MarkNotificationSent(n.ID, errMsg)
			}
			if err != nil {
				return // ntfy is down; try again next cycle
			}
		}
	}
}

// notifyBatchThreshold is how many volumes in one series collapse into a single
// summary push instead of one notification each.
const notifyBatchThreshold = 3

// ntfyMessage is the JSON body posted to the ntfy server.
type ntfyMessage struct {
	Topic    string   `json:"topic"`
	Title    string   `json:"title"`
	Message  string   `json:"message"`
	Priority int      `json:"priority"`
	Tags     []string `json:"tags,omitempty"`
	Click    string   `json:"click,omitempty"`
	Icon     string   `json:"icon,omitempty"`
	Attach   string   `json:"attach,omitempty"`
	Markdown bool     `json:"markdown,omitempty"`
	Actions  []action `json:"actions,omitempty"`
}

type action struct {
	Action string `json:"action"`
	Label  string `json:"label"`
	URL    string `json:"url,omitempty"`
	Clear  bool   `json:"clear,omitempty"`
}

// kindMeta gives each event its emoji and urgency.
func kindMeta(kind string) (tags []string, priority int) {
	switch kind {
	case "new_release":
		return []string{"books", "new"}, 3
	case "new_upcoming":
		return []string{"calendar"}, 2
	case "date_change":
		return []string{"hourglass"}, 2
	case "release_day":
		return []string{"tada", "books"}, 4
	default:
		return []string{"books"}, 3
	}
}

// composeMessage builds one push for a single volume, or a summary for a batch.
func (s *Server) composeMessage(items []Notification) ntfyMessage {
	if len(items) > 1 {
		return s.composeBatch(items)
	}
	n := items[0]
	tags, priority := kindMeta(n.Kind)
	msg := ntfyMessage{
		Title:    displayTitle(n),
		Message:  bodyFor(n),
		Priority: priority,
		Tags:     tags,
		Click:    audibleClick(n.ASIN),
		Attach:   n.ImageURL,
		Icon:     s.cfg.NotifyIconURL,
		Markdown: true,
		Actions:  s.actionsFor(n),
	}
	return msg
}

func (s *Server) composeBatch(items []Notification) ntfyMessage {
	first := items[0]
	tags, _ := kindMeta(first.Kind)
	labels := make([]string, 0, len(items))
	for _, n := range items {
		if n.SeqLabel != "" {
			labels = append(labels, "#"+n.SeqLabel)
		} else {
			labels = append(labels, n.Title)
		}
	}
	body := fmt.Sprintf("%s\n%s", strings.Join(labels, " · "), batchDates(items))
	return ntfyMessage{
		Title:    fmt.Sprintf("%s in %s", describeCount(len(items), first), first.SeriesName),
		Message:  body,
		Priority: 3,
		Tags:     tags,
		Click:    audibleClick(first.ASIN),
		Attach:   first.ImageURL,
		Icon:     s.cfg.NotifyIconURL,
		Markdown: true,
		Actions:  s.actionsFor(first),
	}
}

func describeCount(n int, first Notification) string {
	noun := "new volumes"
	if first.Kind == "new_upcoming" {
		noun = "new pre-orders"
	}
	return fmt.Sprintf("%d %s", n, noun)
}

// batchDates renders "#7 – #11 · 2022-10-26 → 2023-11-15" style context.
func batchDates(items []Notification) string {
	var first, last string
	for _, n := range items {
		if n.ReleaseDate == "" {
			continue
		}
		if first == "" {
			first = n.ReleaseDate
		}
		last = n.ReleaseDate
	}
	if first == "" {
		return ""
	}
	from, to := humanDate(first), humanDate(last)
	if from == to {
		return "Released " + from
	}
	return from + " → " + to
}

// bodyFor is the second line group: series context (only when the title does not
// already name the series), then the date/runtime facts.
func bodyFor(n Notification) string {
	var lines []string
	if line := seriesLine(n); line != "" {
		lines = append(lines, "**"+line+"**")
	}
	if line := factLine(n); line != "" {
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n")
}

// seriesLine is "Chaos Seeds #3", or empty when the title already contains it.
func seriesLine(n Notification) string {
	if n.SeriesName == "" || seriesInTitle(n.SeriesName, n.Title) {
		if n.SeqLabel != "" && !strings.Contains(n.Title, n.SeqLabel) {
			return "#" + n.SeqLabel
		}
		return ""
	}
	line := n.SeriesName
	if n.SeqLabel != "" {
		line += " #" + n.SeqLabel
	}
	return line
}

func factLine(n Notification) string {
	switch n.Kind {
	case "new_upcoming":
		line := "Releases " + humanDate(n.ReleaseDate)
		if d := daysUntil(n.ReleaseDate); d > 0 {
			line += fmt.Sprintf(" · %d days", d)
		}
		return line
	case "date_change":
		if n.Detail != "" && n.ReleaseDate != "" {
			line := humanDate(n.Detail) + " → " + humanDate(n.ReleaseDate)
			if d := daysBetween(n.Detail, n.ReleaseDate); d != 0 {
				line += fmt.Sprintf(" (%+d days)", d)
			}
			return line
		}
		return "Releases " + humanDate(n.ReleaseDate)
	case "release_day":
		line := "Out today"
		if rt := runtimeText(n.RuntimeMin); rt != "" {
			line += " · " + rt
		}
		return line
	default:
		line := "Released " + humanDate(n.ReleaseDate)
		if rt := runtimeText(n.RuntimeMin); rt != "" {
			line += " · " + rt
		}
		return line
	}
}

// displayTitle prefers the volume's own title; a bare "Book 7" or an empty title
// falls back to "Series #7".
func displayTitle(n Notification) string {
	title := strings.TrimSpace(n.Title)
	if title == "" || looksLikeNumberOnly(title) {
		if n.SeqLabel != "" && n.SeriesName != "" {
			return n.SeriesName + " #" + n.SeqLabel
		}
		if title == "" {
			return n.SeriesName
		}
	}
	return title
}

// looksLikeNumberOnly reports titles such as "Book 7", "#7", "Part 2".
func looksLikeNumberOnly(title string) bool {
	t := strings.ToLower(strings.TrimSpace(title))
	t = strings.TrimPrefix(t, "book ")
	t = strings.TrimPrefix(t, "part ")
	t = strings.TrimPrefix(t, "volume ")
	t = strings.TrimPrefix(t, "vol. ")
	t = strings.TrimPrefix(t, "#")
	t = strings.TrimSpace(t)
	if t == "" {
		return false
	}
	for _, r := range t {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// seriesInTitle reports whether the series name already appears in the title,
// ignoring case, punctuation and spacing ("The Land" / "The Land: Alliances").
func seriesInTitle(seriesName, title string) bool {
	s, t := normaliseWords(seriesName), normaliseWords(title)
	if s == "" {
		return false
	}
	return strings.Contains(" "+t+" ", " "+s+" ")
}

func normaliseWords(s string) string {
	var b strings.Builder
	lastSpace := true
	for _, r := range strings.ToLower(s) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			b.WriteRune(r)
			lastSpace = false
			continue
		}
		if !lastSpace {
			b.WriteByte(' ')
			lastSpace = true
		}
	}
	return strings.TrimSpace(b.String())
}

func (s *Server) actionsFor(n Notification) []action {
	acts := []action{{Action: "view", Label: "Audible", URL: audibleClick(n.ASIN)}}
	if s.cfg.AbsPublicURL != "" && n.LibraryID != "" {
		acts = append(acts, action{
			Action: "view",
			Label:  "Audiobookshelf",
			URL:    fmt.Sprintf("%s/library/%s/series/%s", s.cfg.AbsPublicURL, n.LibraryID, n.SeriesID),
		})
	}
	return acts
}

// humanDate turns "2022-10-26" into "26 Oct 2022"; anything else is returned as is.
func humanDate(iso string) string {
	if iso == "" {
		return ""
	}
	t, err := time.Parse("2006-01-02", iso)
	if err != nil {
		return iso
	}
	return t.Format("2 Jan 2006")
}

func runtimeText(min int) string {
	if min <= 0 {
		return ""
	}
	h, m := min/60, min%60
	if h == 0 {
		return fmt.Sprintf("%dm", m)
	}
	if m == 0 {
		return fmt.Sprintf("%dh", h)
	}
	return fmt.Sprintf("%dh %dm", h, m)
}

func daysUntil(iso string) int {
	return daysBetween(todayISO(), iso)
}

func daysBetween(fromISO, toISO string) int {
	from, err1 := time.Parse("2006-01-02", fromISO)
	to, err2 := time.Parse("2006-01-02", toISO)
	if err1 != nil || err2 != nil {
		return 0
	}
	return int(to.Sub(from).Hours() / 24)
}

func audibleClick(asin string) string {
	return "https://" + audibleWWWHost + "/pd/" + asin + "?ipRedirectOverride=true"
}

// pushNtfy posts one message to the ntfy server.
func (s *Server) pushNtfy(msg ntfyMessage) error {
	msg.Topic = s.cfg.NtfyTopic
	raw, _ := json.Marshal(msg)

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
