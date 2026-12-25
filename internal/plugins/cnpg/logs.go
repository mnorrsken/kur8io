/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package cnpg

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"strings"
	"time"
)

// Why a replica's data is of no use any more. Each has its own runbook, so
// that a human can approve one and not another.
const (
	// ClassDamaged: files are missing or cannot be read.
	ClassDamaged = "damaged"
	// ClassOutdated: the primary no longer has the WAL the replica needs.
	ClassOutdated = "outdated"
	// ClassDiverged: the replica has WAL that the primary never had. It may
	// hold writes that were lost in a failover.
	ClassDiverged = "diverged"
)

const (
	// logWindow is how far back the log is read, logTail how many lines and
	// maxLog how many bytes at most.
	logWindow = 15 * time.Minute
	logTail   = 4000
	maxLog    = 16 << 20
	// A message of a running server counts when it came repeatTimes times
	// within the window, over at least repeatSpan, the last one less than
	// repeatFresh ago. Once can be a coincidence during a failover.
	repeatTimes = 3
	repeatSpan  = time.Minute
	repeatFresh = 3 * time.Minute
	// progressFresh is how old the last sign of recovery may be.
	progressFresh = 2 * time.Minute
	// serverLogger is the server's own name in the instance's log.
	serverLogger = "postgres"
	// maxDetail caps the log message in the evidence.
	maxDetail = 300
	// maxUnknown caps why nobody can judge a replica. It names policies too.
	maxUnknown = 800
	// maxExplained is for how many replicas that is said in full: an answer
	// has a limited size. The others get maxUnexplained bytes.
	maxExplained   = 10
	maxUnexplained = 100
)

// logLine is one line of an instance's log: the instance manager's own, one
// of PostgreSQL's CSV log (record), or what a program wrote to stderr (pipe).
type logLine struct {
	TS     time.Time `json:"ts"`
	Logger string    `json:"logger"`
	Msg    string    `json:"msg"`
	Pipe   string    `json:"pipe"`
	Record *struct {
		Severity string `json:"error_severity"`
		SQLState string `json:"sql_state_code"`
		Message  string `json:"message"`
		Detail   string `json:"detail"`
		Backend  string `json:"backend_type"`
	} `json:"record"`
}

// Messages after which the server stopped. Only the server's own processes
// are asked, never a client's session, whose user can write any text.
var (
	damagedFatal = regexp.MustCompile(`could not locate (a valid|required) checkpoint record` +
		`|invalid checkpoint record|invalid (primary )?checkpoint link` +
		`|read too few bytes|could not read file .*: read \d+ of \d+` +
		`|incorrect checksum in control file` +
		`|(contains|has) (invalid data|incorrect checksum)|contains invalid magic number` +
		`|WAL contains references to invalid pages|invalid page in block` +
		`|could not access status of transaction` +
		`|could not open (file|directory) .*: No such file or directory`)
	// divergedFatal also comes from a server that runs: its WAL receiver.
	divergedFatal = regexp.MustCompile(`requested timeline \d+ is not a child of this server's history` +
		`|requested timeline \d+ does not contain minimum recovery point` +
		`|requested starting point \S+ on timeline \d+ is not in this server's history`)
	// notDamage is trouble with the disk or its settings, not with the data:
	// new data in the same place does not help.
	notDamage = regexp.MustCompile(`Input/output error|Permission denied|No space left|Read-only file system|` +
		`Too many open files|Stale file handle|Transport endpoint`)
	// rawStop is the server's own output before its log is open.
	rawStop     = regexp.MustCompile(`(FATAL|PANIC):  (.*)`)
	controlFile = regexp.MustCompile(`(?i)invalid WAL segment size in control file` +
		`|calculated CRC checksum does not match value stored in (file|control file)`)
	rewindFailed = regexp.MustCompile(`^pg_rewind: (error|fatal): (could not find previous WAL record` +
		`|could not find common ancestor|could not open file ".*pg_wal/)`)
)

// Messages of a server that runs and does not get on.
var (
	outdatedMsg = regexp.MustCompile(`requested WAL segment \S+ has already been removed` +
		`|can no longer access replication slot|This replication slot has been invalidated`)
	aheadMsg = regexp.MustCompile(`request(ed|ing) start(ing)? point (\S+) on timeline \d+ is ahead of the ` +
		`(upstream server's flush position|WAL flush position of this server)`)
	// brokenRecord is normal once, at the end of the WAL the replica has.
	// The same place again and again, while the primary is far past it, means
	// that the replica's WAL up to there is not the primary's.
	brokenRecord = regexp.MustCompile(`(record with incorrect prev-link \S+|invalid resource manager ID \d+` +
		`|incorrect resource manager data checksum in record|unexpected pageaddr \S+ in WAL segment .*` +
		`|invalid magic number \S+ in WAL segment .*|record with invalid length) at (\S+/[0-9A-F]+)`)
	redoMsg     = regexp.MustCompile(`^redo in progress, .*current LSN: (\S+)`)
	restoredMsg = regexp.MustCompile(`^restored log file "([^"]+)" from archive`)
)

// finding is what a log says about the replica's data.
type finding struct {
	// class is ClassDamaged, ClassOutdated, ClassDiverged, or "" when the log
	// proves nothing.
	class, detail string
	// lsn is where the replica's WAL goes wrong, if that is the proof; it
	// counts only when the primary is past it.
	lsn string
}

// logs is what one container log says.
type logs struct {
	// stopped is the last reason the server stopped with, and running what
	// it repeats while it runs.
	stopped, running finding
	// receiver is the WAL receiver's last complaint.
	receiver string
	// recovering: the server replays WAL and gets on.
	recovering bool
}

// seen counts one message.
type seen struct {
	finding
	n           int
	first, last time.Time
}

// readLogs reads one container's log. Lines it does not know are skipped.
func readLogs(r io.Reader, now time.Time) (logs, error) {
	var out logs
	repeated, progress := map[string]*seen{}, map[string]bool{}
	sc := bufio.NewScanner(io.LimitReader(r, maxLog))
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		var l logLine
		if json.Unmarshal(sc.Bytes(), &l) != nil || l.TS.IsZero() || now.Sub(l.TS) > logWindow {
			continue
		}
		if f, ok := l.stopped(); ok {
			out.stopped = f
		}
		if l.Logger == serverLogger && l.Record != nil && l.Record.Backend == "walreceiver" && l.Record.Severity == "FATAL" {
			out.receiver = text(l.Record.Message)
		}
		if f, key, ok := l.repeats(); ok {
			s := repeated[key]
			if s == nil {
				s = &seen{first: l.TS}
				repeated[key] = s
			}
			s.finding, s.last = f, l.TS
			s.n++
		}
		if where := l.progress(); where != "" && now.Sub(l.TS) <= progressFresh {
			progress[where] = true
		}
	}
	if err := sc.Err(); err != nil {
		return logs{}, fmt.Errorf("reading the log: %w", err)
	}
	// Two different places in the WAL: it moves.
	out.recovering = len(progress) > 1
	for _, s := range repeated {
		if s.n < repeatTimes || s.last.Sub(s.first) < repeatSpan || now.Sub(s.last) > repeatFresh {
			continue
		}
		// Diverged first: it is the one a human may want to look at.
		if out.running.class == "" || (s.class == ClassDiverged && out.running.class != ClassDiverged) {
			out.running = s.finding
		}
	}
	return out, nil
}

// server reports whether one of the server's own processes wrote the line.
func (l *logLine) server() bool {
	if l.Logger != serverLogger || l.Record == nil {
		return false
	}
	switch l.Record.Backend {
	case "startup", "postmaster", "checkpointer":
		return true
	}
	return false
}

func text(parts ...string) string { return short(strings.Join(parts, " "), maxDetail) }

// short makes s one line of at most n bytes.
func short(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > n {
		s = strings.ToValidUTF8(s[:n], "")
	}
	return s
}

// stopped says why the server stopped, if the line says so.
func (l *logLine) stopped() (finding, bool) {
	switch {
	case l.Logger == "pg_controldata" && l.Pipe != "":
		if m := controlFile.FindString(l.Msg); m != "" {
			return finding{class: ClassDamaged, detail: text("pg_controldata:", m)}, true
		}
	case l.Logger == "pg_rewind" && l.Pipe != "":
		if rewindFailed.MatchString(l.Msg) && !notDamage.MatchString(l.Msg) {
			return finding{class: ClassDiverged, detail: text(l.Msg)}, true
		}
	case l.Logger == serverLogger && l.Record == nil && l.Pipe != "":
		m := rawStop.FindStringSubmatch(l.Msg)
		// The control file itself says whether it is damaged or only made by
		// another version.
		if m != nil && !strings.Contains(m[2], "database files are incompatible with server") {
			return stop(m[1], "", m[2]), true
		}
	case l.server() && (l.Record.Severity == "FATAL" || l.Record.Severity == "PANIC"):
		return stop(l.Record.Severity, l.Record.SQLState, l.Record.Message+" "+l.Record.Detail), true
	}
	return finding{}, false
}

// stop judges the message the server stopped with. One without a class
// replaces an older one all the same: only the last stop counts.
func stop(severity, sqlState, msg string) finding {
	f := finding{detail: text(severity+":", msg)}
	switch {
	case notDamage.MatchString(msg):
	case divergedFatal.MatchString(msg):
		f.class = ClassDiverged
	// XX001 is PostgreSQL's code for corrupted data.
	case sqlState == "XX001" || damagedFatal.MatchString(msg):
		f.class = ClassDamaged
	}
	return f
}

// repeats returns what a running server that does not get on says, and a key
// that is the same for the same trouble.
func (l *logLine) repeats() (finding, string, bool) {
	if l.Logger != serverLogger || l.Record == nil {
		return finding{}, "", false
	}
	msg := l.Record.Message
	f := finding{detail: text(msg, l.Record.Detail)}
	switch l.Record.Backend {
	case "walreceiver":
		if outdatedMsg.MatchString(msg) {
			f.class = ClassOutdated
			return f, ClassOutdated, true
		}
		if m := aheadMsg.FindStringSubmatch(msg); m != nil {
			f.class = ClassDiverged
			return f, "ahead " + m[3], true
		}
		if divergedFatal.MatchString(msg) {
			f.class = ClassDiverged
			return f, "history", true
		}
	case "startup":
		if m := brokenRecord.FindStringSubmatch(msg); m != nil {
			f.class, f.lsn = ClassDiverged, m[2]
			return f, "record " + m[2], true
		}
	}
	return finding{}, "", false
}

// progress returns the place in the WAL a recovery has reached, if the line
// names one.
func (l *logLine) progress() string {
	if !l.server() {
		return ""
	}
	for _, re := range []*regexp.Regexp{redoMsg, restoredMsg} {
		if m := re.FindStringSubmatch(l.Record.Message); m != nil {
			return m[1]
		}
	}
	return ""
}
