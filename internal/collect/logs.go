package collect

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/KutiaIO/argocd-doctor/internal/model"
)

// Messages of the application controller. Checked in v2.12.3, v2.14.21,
// v3.4.19, v3.5.13 and v3.6.7 (controller/appcontroller.go and controller/state.go).
const (
	msgReconciled = "Reconciliation completed"
	msgRefresh    = "Requesting app refresh caused by object update" // debug before v3.5
	msgManifests  = "GetRepoObjs stats"
	msgAutoSync   = "Initiated automated sync to"
	msgCause      = "Refreshing app status (" // comes before each "Reconciliation completed"
)

var (
	interesting = [][]byte{[]byte(msgReconciled), []byte(msgRefresh), []byte(msgManifests), []byte(msgAutoSync), []byte(msgCause)}
	ansi        = regexp.MustCompile(`\x1b\[[0-9;]*m`)
	// Text format when colors are forced: INFO[2026-01-02T15:04:05Z] message   key=value
	coloredLine = regexp.MustCompile(`^(TRAC|DEBU|INFO|WARN|ERRO)[A-Z]*\[[^\]]*\]\s?(.*)$`)
	// The cause when the interval passed. It has "never" for a new Application,
	// which has to be compared whatever the interval is.
	expired    = regexp.MustCompile(`comparison expired, requesting (hard )?refresh\. reconciledAt: \d.*, expiry: ([0-9a-z.]+)\)`)
	firstField = regexp.MustCompile(`\s+[A-Za-z_][\w.-]*=`)
)

// podLog is what one controller pod logged.
type podLog struct {
	lines       int
	first       time.Time
	refreshSeen bool
	debugSeen   bool
	apps        map[string]*model.AppActivity

	cause              map[string]string // of the reconciliation in progress, by Application
	interval, hardTime time.Duration
}

const (
	causePeriodic = "periodic"
	causeHard     = "hard"
)

// parseLog reads a controller log in JSON or text format. Every line must start
// with the timestamp that the Kubernetes API adds.
func parseLog(r io.Reader) (*podLog, error) {
	out := &podLog{apps: map[string]*model.AppActivity{}, cause: map[string]string{}}
	br := bufio.NewReaderSize(r, 64*1024)
	for {
		line, err := br.ReadBytes('\n')
		if len(line) > 0 {
			out.add(bytes.TrimRight(line, "\r\n"))
		}
		if err == io.EOF {
			return out, nil
		}
		if err != nil {
			return out, err
		}
	}
}

func (p *podLog) add(line []byte) {
	stamp, rest, ok := bytes.Cut(line, []byte(" "))
	if !ok {
		return
	}
	at, err := time.Parse(time.RFC3339Nano, string(stamp))
	if err != nil {
		return
	}
	p.lines++
	if p.first.IsZero() || at.Before(p.first) {
		p.first = at
	}
	if !p.debugSeen {
		p.debugSeen = bytes.Contains(rest, []byte(`"level":"debug"`)) ||
			bytes.Contains(rest, []byte("level=debug")) || bytes.Contains(rest, []byte("DEBU"))
	}
	for _, m := range interesting {
		if bytes.Contains(rest, m) {
			if fields := parseFields(rest); fields != nil {
				p.record(fields)
			}
			return
		}
	}
}

func (p *podLog) record(f map[string]string) {
	msg := f["msg"]
	name := f["application"]
	namespace, hasNamespace := f["app-namespace"]
	if name == "" {
		return
	}
	key := namespace + "/" + name
	if !hasNamespace {
		// v2 writes the qualified name in this message. In any other, a missing
		// namespace means the audit log, which repeats the automated sync message.
		if msg != msgManifests || !strings.Contains(name, "/") {
			return
		}
		key = name
	}
	app := p.apps[key]
	if app == nil {
		app = model.NewAppActivity()
		p.apps[key] = app
	}
	switch {
	case strings.HasPrefix(msg, msgCause):
		p.cause[key] = ""
		if m := expired.FindStringSubmatch(msg); m != nil {
			// The last value wins, since the interval changes when the pod restarts.
			d, err := time.ParseDuration(m[2])
			switch {
			case err != nil:
			case m[1] != "":
				p.cause[key], p.hardTime = causeHard, d
			default:
				p.cause[key], p.interval = causePeriodic, d
			}
		}
	case msg == msgReconciled:
		cause := p.cause[key]
		delete(p.cause, key)
		ms, err := strconv.ParseFloat(f["time_ms"], 64)
		if err != nil {
			return
		}
		level, err := strconv.Atoi(f["comparison-level"])
		if err != nil {
			return
		}
		app.Count++
		app.TotalMs += ms
		app.ByLevel[level] = append(app.ByLevel[level], ms)
		switch cause {
		case causePeriodic:
			app.Periodic.Count++
			app.Periodic.Ms += ms
		case causeHard:
			app.Hard.Count++
			app.Hard.Ms += ms
		}
		for k, v := range f {
			if strings.HasSuffix(k, "_ms") && k != "time_ms" {
				if n, err := strconv.ParseFloat(v, 64); err == nil {
					app.StepMs[k] += n
				}
			}
		}
	case msg == msgRefresh:
		p.refreshSeen = true
		if f["comparison-level"] == "0" {
			return // only refreshes the resource tree
		}
		group, _, ok := strings.Cut(f["api-version"], "/")
		if !ok {
			group = ""
		}
		app.RefreshedBy[model.GroupKind{Group: group, Kind: f["kind"]}]++
	case msg == msgManifests:
		if ms, err := strconv.ParseFloat(f["manifests_ms"], 64); err == nil {
			app.ManifestMs = append(app.ManifestMs, ms)
		}
	case strings.HasPrefix(msg, msgAutoSync):
		target := strings.Trim(strings.TrimSpace(strings.TrimPrefix(msg, msgAutoSync)), "'")
		app.AutoSyncs[target]++
	}
}

// parseFields reads one log line in either format and returns nil if it is not
// a structured line. The message is under "msg".
func parseFields(line []byte) map[string]string {
	line = bytes.TrimSpace(line)
	if len(line) > 0 && line[0] == '{' {
		var raw map[string]any
		dec := json.NewDecoder(bytes.NewReader(line))
		dec.UseNumber()
		if dec.Decode(&raw) != nil {
			return nil
		}
		out := make(map[string]string, len(raw))
		for k, v := range raw {
			switch v := v.(type) {
			case string:
				out[k] = v
			case json.Number:
				out[k] = v.String()
			}
		}
		return out
	}
	text := ansi.ReplaceAllString(string(line), "")
	if m := coloredLine.FindStringSubmatch(text); m != nil {
		msg, fields := m[2], ""
		if loc := firstField.FindStringIndex(m[2]); loc != nil {
			msg, fields = m[2][:loc[0]], m[2][loc[0]:]
		}
		out := parseLogfmt(fields)
		out["msg"] = strings.TrimSpace(msg)
		return out
	}
	return parseLogfmt(text)
}

// parseLogfmt reads key=value and key="quoted value" pairs.
func parseLogfmt(s string) map[string]string {
	out := map[string]string{}
	for {
		s = strings.TrimLeft(s, " \t")
		key, rest, ok := strings.Cut(s, "=")
		if !ok {
			return out
		}
		if i := strings.LastIndexAny(key, " \t"); i >= 0 {
			key = key[i+1:]
		}
		if strings.HasPrefix(rest, `"`) {
			quoted, err := strconv.QuotedPrefix(rest)
			if err != nil {
				return out
			}
			value, err := strconv.Unquote(quoted)
			if err != nil {
				return out
			}
			out[key], s = value, rest[len(quoted):]
			continue
		}
		value, tail, _ := strings.Cut(rest, " ")
		out[key], s = value, tail
	}
}

// mergeLogs joins the logs of all controller pods. Rates use the period that
// each pod really covers, which log rotation can make shorter than requested.
func mergeLogs(pods []*podLog, now time.Time) model.Logs {
	out := model.Logs{Available: true, Apps: map[string]*model.AppActivity{}}
	for _, p := range pods {
		out.Lines += p.lines
		out.RefreshLogged = out.RefreshLogged || p.refreshSeen
		out.DebugLogged = out.DebugLogged || p.debugSeen
		out.Interval, out.HardInterval = max(out.Interval, p.interval), max(out.HardInterval, p.hardTime)
		if p.first.IsZero() {
			continue
		}
		span := now.Sub(p.first)
		if span > out.Span {
			out.Span = span
		}
		for key, a := range p.apps {
			t := out.Apps[key]
			if t == nil {
				t = model.NewAppActivity()
				out.Apps[key] = t
			}
			t.Count += a.Count
			t.TotalMs += a.TotalMs
			if span > 0 {
				t.PerHour += float64(a.Count) / span.Hours()
			}
			addRefreshes(&t.Periodic, a.Periodic, span)
			addRefreshes(&t.Hard, a.Hard, span)
			t.ManifestMs = append(t.ManifestMs, a.ManifestMs...)
			for level, ms := range a.ByLevel {
				t.ByLevel[level] = append(t.ByLevel[level], ms...)
			}
			for k, v := range a.StepMs {
				t.StepMs[k] += v
			}
			for k, v := range a.RefreshedBy {
				t.RefreshedBy[k] += v
			}
			for k, v := range a.AutoSyncs {
				t.AutoSyncs[k] += v
			}
		}
	}
	return out
}

func addRefreshes(total *model.Refreshes, r model.Refreshes, span time.Duration) {
	total.Count += r.Count
	total.Ms += r.Ms
	if span > 0 {
		total.PerHour += float64(r.Count) / span.Hours()
		total.SecondsPerHour += r.Ms / 1000 / span.Hours()
	}
}
