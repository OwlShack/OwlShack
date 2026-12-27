package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"testing"
	"time"

	meshcore "github.com/OwlShack/meshcore-go"

	repeaterclient "github.com/OwlShack/OwlShack/internal/client/repeater"
	"github.com/OwlShack/OwlShack/internal/monitor"
	"github.com/OwlShack/OwlShack/internal/store"
	"github.com/OwlShack/OwlShack/internal/telemetry"
)

// pushingSensor is a 1.18 sensor we're logged into: it answers telemetry, and subscribe as subErr says.
type pushingSensor struct {
	offAirNode
	telemetryErr error
	subErr       error
	subs         []uint16
	deltas       []meshcore.LPPDataValue
	problem      repeaterclient.PushProblem
}

func (n *pushingSensor) SendOwnerInfoReq(string, time.Duration) (*repeaterclient.OwnerInfo, error) {
	return nil, repeaterclient.ErrNoReply
}

func (n *pushingSensor) PushProblem(string) repeaterclient.PushProblem {
	if n.problem == "" {
		return repeaterclient.PushNoProblem
	}
	return n.problem
}

func (n *pushingSensor) SetPushProblem(_ string, p repeaterclient.PushProblem) { n.problem = p }

func (n *pushingSensor) SendTelemetryReq(string, time.Duration) (*telemetry.Telemetry, error) {
	if n.telemetryErr != nil {
		return nil, n.telemetryErr
	}
	return telemetry.Parse([]byte{2, meshcore.LPPTemperature, 0x00, 0xD7})
}

func (n *pushingSensor) SendSubscribe(_ string, secs uint16, deltas []meshcore.LPPDataValue, _ time.Duration) (meshcore.SubscribeReply, error) {
	n.subs = append(n.subs, secs)
	n.deltas = deltas
	return meshcore.SubscribeReply{ExpirySecs: secs}, n.subErr
}

func newSensorCollector(t *testing.T) *sensorCollector {
	return &sensorCollector{admin: &repeaterCollector{db: newHealthBackend(t).db, log: slog.New(slog.NewTextHandler(io.Discard, nil))}}
}

var watchTemp = []store.PushDelta{{Channel: 2, Type: int(meshcore.LPPTemperature), Value: 0.5, Name: "Temperature"}}

// Each poll of a pushing sensor reads its telemetry, then renews the watch to outlast the next poll.
func TestSensorCollect_RenewsTheWatch(t *testing.T) {
	t.Parallel()
	sc := newSensorCollector(t)
	node := &pushingSensor{offAirNode: offAirNode{session: &repeaterclient.Session{IsAdmin: true}}}
	res, err := sc.collect(t.Context(), node, monitor.Target{Pubkey: make([]byte, 32), IntervalSecs: 3600}, 1, "sens", func() ([]store.PushDelta, error) { return watchTemp, nil })
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Readings) != 1 || res.Readings[0].Value != 21.5 || res.RetryFailure {
		t.Errorf("result %+v, want the temperature and no retry", res)
	}
	want := []meshcore.LPPDataValue{{Channel: 2, Type: meshcore.LPPTemperature, Value: 0.5}}
	if len(node.subs) != 1 || node.subs[0] != 4200 || fmt.Sprint(node.deltas) != fmt.Sprint(want) {
		t.Errorf("subscribed %v with %+v, want once for 4200 s with %+v", node.subs, node.deltas, want)
	}
}

// A refusal is the sensor's set-up, not a failed poll: the readings stand and nothing retries early.
func TestSensorCollect_RefusedKeepsThePoll(t *testing.T) {
	t.Parallel()
	sc := newSensorCollector(t)
	node := &pushingSensor{offAirNode: offAirNode{session: &repeaterclient.Session{IsAdmin: true}}, subErr: fmt.Errorf("%w: %w", repeaterclient.ErrRejected, repeaterclient.ErrSubscribeRefused)}
	res, err := sc.collect(t.Context(), node, monitor.Target{Pubkey: make([]byte, 32)}, 1, "sens", func() ([]store.PushDelta, error) { return watchTemp, nil })
	if err != nil || len(res.Readings) != 1 || res.RetryFailure {
		t.Errorf("res %+v err %v, want the readings and no retry", res, err)
	}
}

// An unanswered subscribe leaves the watch to lapse, so the poll retries soon.
func TestSensorCollect_UnansweredSubscribeRetries(t *testing.T) {
	t.Parallel()
	sc := newSensorCollector(t)
	node := &pushingSensor{offAirNode: offAirNode{session: &repeaterclient.Session{IsAdmin: true}}, subErr: repeaterclient.ErrNoReply}
	res, err := sc.collect(t.Context(), node, monitor.Target{Pubkey: make([]byte, 32)}, 1, "sens", func() ([]store.PushDelta, error) { return watchTemp, nil })
	if err != nil || len(res.Readings) != 1 || !res.RetryFailure {
		t.Errorf("res %+v err %v, want the readings and a retry", res, err)
	}
}

// A request the encoder or sensor turns down would only be turned down again, so it costs no early retry.
func TestSensorCollect_RejectedSubscribeDoesNotRetry(t *testing.T) {
	t.Parallel()
	sc := newSensorCollector(t)
	node := &pushingSensor{offAirNode: offAirNode{session: &repeaterclient.Session{IsAdmin: true}}, subErr: fmt.Errorf("%w: too big", repeaterclient.ErrRejected)}
	res, err := sc.collect(t.Context(), node, monitor.Target{Pubkey: make([]byte, 32)}, 1, "sens", func() ([]store.PushDelta, error) { return watchTemp, nil })
	if err != nil || res.RetryFailure {
		t.Errorf("res %+v err %v, want no retry", res, err)
	}
}

// Push turned off while the poll was reading telemetry starts no watch after the stop.
func TestSensorCollect_PushOffMidPoll(t *testing.T) {
	t.Parallel()
	sc := newSensorCollector(t)
	node := &pushingSensor{offAirNode: offAirNode{session: &repeaterclient.Session{IsAdmin: true}}}
	if _, err := sc.collect(t.Context(), node, monitor.Target{Pubkey: make([]byte, 32)}, 1, "sens", func() ([]store.PushDelta, error) { return nil, nil }); err != nil {
		t.Fatal(err)
	}
	if len(node.subs) != 0 {
		t.Errorf("subscribed %v after push was turned off", node.subs)
	}
}

// A contact that can't be read keeps the readings, asks for no watch and tries again soon.
func TestSensorCollect_UnreadableContactRetries(t *testing.T) {
	t.Parallel()
	sc := newSensorCollector(t)
	node := &pushingSensor{offAirNode: offAirNode{session: &repeaterclient.Session{IsAdmin: true}}}
	res, err := sc.collect(t.Context(), node, monitor.Target{Pubkey: make([]byte, 32)}, 1, "sens", func() ([]store.PushDelta, error) { return nil, errors.New("disk") })
	if err != nil || len(res.Readings) != 1 || !res.RetryFailure || len(node.subs) != 0 {
		t.Errorf("res %+v err %v subs %v, want the readings, a retry and no subscribe", res, err, node.subs)
	}
}

// A sensor that doesn't answer its telemetry gets no subscribe either.
func TestSensorCollect_QuietSensorIsNotSubscribed(t *testing.T) {
	t.Parallel()
	sc := newSensorCollector(t)
	node := &pushingSensor{offAirNode: offAirNode{session: &repeaterclient.Session{IsAdmin: true}}, telemetryErr: repeaterclient.ErrNoReply}
	if _, err := sc.collect(t.Context(), node, monitor.Target{Pubkey: make([]byte, 32)}, 1, "sens", func() ([]store.PushDelta, error) { return watchTemp, nil }); !errors.Is(err, repeaterclient.ErrNoReply) {
		t.Errorf("err %v, want no reply", err)
	}
	if len(node.subs) != 0 {
		t.Errorf("subscribed %v, want nothing", node.subs)
	}
}

// pushingRepeater answers a poll and owner info; it answers subscribe number i with subErrs[i], the last one from then on.
type pushingRepeater struct {
	pushingSensor
	version string // "" leaves owner info unanswered too
	asked   int
	subErrs []error
	relogin *repeaterclient.Session
}

func (n *pushingRepeater) SendLogin(string, string, time.Duration) (*repeaterclient.LoginResult, error) {
	n.loginsTry++
	if n.relogin == nil {
		return nil, repeaterclient.ErrNoReply
	}
	n.session = n.relogin
	return &repeaterclient.LoginResult{Success: true}, nil
}

func (n *pushingRepeater) SendSubscribe(pk string, secs uint16, deltas []meshcore.LPPDataValue, d time.Duration) (meshcore.SubscribeReply, error) {
	n.subErr = n.subErrs[min(len(n.subs), len(n.subErrs)-1)]
	return n.pushingSensor.SendSubscribe(pk, secs, deltas, d)
}

func (n *pushingRepeater) SendOwnerInfoReq(string, time.Duration) (*repeaterclient.OwnerInfo, error) {
	n.asked++
	if n.version == "" {
		return nil, repeaterclient.ErrNoReply
	}
	return &repeaterclient.OwnerInfo{FirmwareVersion: n.version}, nil
}

// A repeater's silence is told apart: firmware before 1.19 has no subscribe and is polled as usual, while a lost packet is asked again or retried soon.
func TestRepeaterCollect_Push(t *testing.T) {
	t.Parallel()
	silent, refused := repeaterclient.ErrNoReply, fmt.Errorf("%w: %w", repeaterclient.ErrRejected, repeaterclient.ErrSubscribeRefused)
	admin := repeaterclient.Session{IsAdmin: true, Permissions: 3}
	readOnly := repeaterclient.Session{Permissions: 1}
	guest := repeaterclient.Session{}
	for _, tc := range []struct {
		name    string
		session repeaterclient.Session
		relogin *repeaterclient.Session
		problem repeaterclient.PushProblem // known from an earlier poll
		version string
		subErrs []error

		subs, asked, logins int
		wantProblem         repeaterclient.PushProblem
		retry               bool
	}{
		{name: "answers", session: admin, subErrs: []error{nil}, subs: 1},
		{name: "a read-only login may subscribe", session: readOnly, subErrs: []error{nil}, subs: 1},
		{name: "refuses", session: admin, version: "v1.19.0", subErrs: []error{refused}, subs: 1},
		{name: "old firmware", session: admin, version: "v1.18.0", subErrs: []error{silent}, subs: 2, asked: 1, wantProblem: repeaterclient.PushUnsupported},
		{name: "an OwlShack repeater, one packet lost", session: admin, version: "v1.6.1", subErrs: []error{silent, nil}, subs: 2, asked: 1},
		{name: "known old firmware is asked once", session: admin, problem: repeaterclient.PushUnsupported, version: "v1.18.0", subErrs: []error{silent}, subs: 1, wantProblem: repeaterclient.PushUnsupported},
		{name: "a lost packet is sent again", session: admin, version: "v1.19.0", subErrs: []error{silent, nil}, subs: 2, asked: 1},
		{name: "1.19 silent twice retries soon", session: admin, version: "v1.19.1-abc", subErrs: []error{silent}, subs: 2, asked: 1, retry: true},
		{name: "a build with its own numbering, silent twice", session: admin, version: "myfork", subErrs: []error{silent}, subs: 2, asked: 1, wantProblem: repeaterclient.PushUnsupported},
		{name: "a repeater that went quiet says nothing of its firmware", session: admin, subErrs: []error{silent}, subs: 1, asked: 1, retry: true},
		{name: "a guest login is not sent", session: guest, subErrs: []error{nil}, logins: 1, wantProblem: repeaterclient.PushGuestLogin},
		{name: "a better saved password is used", session: guest, relogin: &readOnly, subErrs: []error{nil}, logins: 1, subs: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rc := newSensorCollector(t).admin
			node := &pushingRepeater{version: tc.version, subErrs: tc.subErrs, relogin: tc.relogin}
			node.session, node.back, node.problem = &tc.session, true, tc.problem
			res, err := rc.collectAndWatch(t.Context(), node, monitor.Target{Pubkey: make([]byte, 32), Kind: "repeater", IntervalSecs: 3000, Probes: []string{"status", "telemetry"}}, 1, "rpt", func() ([]store.PushDelta, error) { return watchTemp, nil })
			if err != nil {
				t.Fatal(err)
			}
			if len(res.Readings) < 2 {
				t.Errorf("%d readings, want the poll's status and telemetry kept", len(res.Readings))
			}
			if len(node.subs) != tc.subs || node.asked != tc.asked || node.loginsTry != tc.logins || node.problem != tc.wantProblem || res.RetryFailure != tc.retry {
				t.Errorf("%d subscribes, %d owner requests, %d logins, problem %q, retry %v; want %d, %d, %d, %q, %v",
					len(node.subs), node.asked, node.loginsTry, node.problem, res.RetryFailure, tc.subs, tc.asked, tc.logins, tc.wantProblem, tc.retry)
			}
			for _, secs := range node.subs {
				if secs != 3600 {
					t.Errorf("asked for %d s, want the repeater's longest, 3600", secs)
				}
			}
		})
	}
}

// With push off a repeater's poll asks for no watch.
func TestRepeaterCollect_PushOff(t *testing.T) {
	t.Parallel()
	node := &pushingRepeater{subErrs: []error{nil}}
	node.session, node.back = &repeaterclient.Session{IsAdmin: true}, true
	if _, err := newSensorCollector(t).admin.collectAndWatch(t.Context(), node, monitor.Target{Pubkey: make([]byte, 32), Kind: "repeater", Probes: []string{"status"}}, 1, "rpt", func() ([]store.PushDelta, error) { return nil, nil }); err != nil {
		t.Fatal(err)
	}
	if len(node.subs) != 0 {
		t.Errorf("subscribed %v with push off", node.subs)
	}
}

func TestMonitorInterval(t *testing.T) {
	t.Parallel()
	push := store.ContactMetadata{MonitorPush: true}
	for _, tc := range []struct {
		name    string
		kind    string
		m       store.ContactMetadata
		problem repeaterclient.PushProblem
		want    int64
	}{
		{"pushing gets the short default", "sensor", push, repeaterclient.PushNoProblem, pushIntervalSecs},
		{"a repeater's is inside its hour", "repeater", push, repeaterclient.PushNoProblem, repeaterPushIntervalSecs},
		{"refused falls back to the normal default", "sensor", push, repeaterclient.PushNoRegion, 0},
		{"old firmware falls back too", "repeater", push, repeaterclient.PushUnsupported, 0},
		{"the operator's interval wins", "sensor", store.ContactMetadata{MonitorPush: true, MonitorIntervalSecs: 900}, repeaterclient.PushNoProblem, 900},
		{"push off", "sensor", store.ContactMetadata{}, repeaterclient.PushNoProblem, 0},
		{"a companion never pushes", "companion", push, repeaterclient.PushNoProblem, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := monitorInterval(tc.kind, tc.m, tc.problem); got != tc.want {
				t.Errorf("interval %d, want %d", got, tc.want)
			}
		})
	}
}

func TestPushWatchSecs(t *testing.T) {
	t.Parallel()
	for in, want := range map[int64]uint16{0: uint16(monitor.DefaultIntervalSecs + 600), 3600: 4200, 64800: 65400, 86400: 65535} {
		if got := pushWatchSecs("sensor", in); got != want {
			t.Errorf("sensor: pushWatchSecs(%d) = %d, want %d", in, got, want)
		}
	}
	for in, want := range map[int64]uint16{0: 3600, 900: 1500, 3000: 3600} {
		if got := pushWatchSecs("repeater", in); got != want {
			t.Errorf("repeater: pushWatchSecs(%d) = %d, want %d", in, got, want)
		}
	}
}

func TestFirmwareVersion(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{"v1.19.0": "1 19 true", "1.8": "1 8 true", "v2.0.1-dev": "2 0 true", "dev-1.19": "0 0 false", "": "0 0 false"} {
		major, minor, ok := firmwareVersion(in)
		if got := fmt.Sprint(major, minor, ok); got != want {
			t.Errorf("firmwareVersion(%q) = %s, want %s", in, got, want)
		}
	}
}

// A push is kept only while its contact still asks for pushes.
func TestPushContact(t *testing.T) {
	t.Parallel()
	db := newHealthBackend(t).db
	ctx := t.Context()
	c := store.Companion{Name: "home"}
	pk := make([]byte, 32)
	pk[0] = 0x5e
	var err error
	db.WriteSync(func() {
		if err = db.Companions.Create(ctx, &c); err == nil {
			err = db.Contacts.Add(ctx, c.ID, pk, "sens", "SENSOR")
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	set := func(m store.ContactMetadata) {
		db.WriteSync(func() { err = db.Contacts.UpdateMetadata(ctx, c.ID, pk, m) })
		if err != nil {
			t.Fatal(err)
		}
	}
	set(store.ContactMetadata{Monitor: true, MonitorPush: true, MonitorPushDeltas: watchTemp})
	if ct, err := pushContact(ctx, db, c.ID, pk); ct == nil || err != nil {
		t.Errorf("a pushing sensor's push was turned away (%v)", err)
	}
	set(store.ContactMetadata{Monitor: false, MonitorPush: true, MonitorPushDeltas: watchTemp})
	if ct, err := pushContact(ctx, db, c.ID, pk); ct != nil || err != nil {
		t.Errorf("a push was kept with monitoring off (%v)", err)
	}
	db.WriteSync(func() { err = db.Contacts.Delete(ctx, c.ID, pk) })
	if err != nil {
		t.Fatal(err)
	}
	if ct, err := pushContact(ctx, db, c.ID, pk); ct != nil || err != nil {
		t.Errorf("a push was kept for a deleted contact (%v)", err)
	}
}

// A read that fails is never taken for push turned off, which would stop the node's watch, nor for a contact without a password.
func TestFailedContactReadIsAnError(t *testing.T) {
	t.Parallel()
	db := newHealthBackend(t).db
	rc := newRepeaterCollector(newCompanionRegistry(), db, nil)
	pk := make([]byte, 32)
	if w, err := rc.pushWatch(t.Context(), 1, pk)(); w != nil || err != nil {
		t.Errorf("no contact: %v, %v, want nothing wanted", w, err)
	}
	if pw, err := rc.password(t.Context(), 1, pk); pw != "" || err != nil {
		t.Errorf("no contact: %q, %v, want a blank password", pw, err)
	}
	broken, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := rc.pushWatch(broken, 1, pk)(); err == nil {
		t.Error("a failed read reads as push turned off")
	}
	if _, err := rc.password(broken, 1, pk); err == nil {
		t.Error("a failed read reads as a blank password")
	}
}

func TestTakesTarget(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                       string
		taken, takenPushes, pushes bool
		want                       bool
	}{
		{"first companion", false, false, false, true},
		{"a later plain one stays out", true, false, false, false},
		{"a later pushing one takes over, as only it subscribes", true, false, true, true},
		{"the first pushing one keeps it", true, true, true, false},
	} {
		if got := takesTarget(tc.taken, tc.takenPushes, tc.pushes); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}
