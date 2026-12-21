package maintenance

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"
)

// testNow is the fixed clock every test runs at.
var testNow = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

// storedWindow builds a normalized window for seeding a fake store.
func storedWindow(hostID string, startsAt, endsAt time.Time, reason string) Window {
	window := Window{HostID: hostID, StartsAt: startsAt, EndsAt: endsAt, Reason: reason, Created: testNow}
	window.ID = windowID(hostID, endsAt, reason)
	return window
}

// intPtr is the pointer the durationMinutes request field needs.
func intPtr(value int) *int { return &value }

func TestActive(t *testing.T) {
	covering := storedWindow("node-1", testNow.Add(-time.Hour), testNow.Add(time.Hour), "")
	cases := []struct {
		name    string
		windows []Window
		hostID  string
		at      time.Time
		want    bool
	}{
		{"empty", nil, "node-1", testNow, false},
		{"covering", []Window{covering}, "node-1", testNow, true},
		{"at start", []Window{covering}, "node-1", covering.StartsAt, true},
		{"at end", []Window{covering}, "node-1", covering.EndsAt, false},
		{"before start", []Window{covering}, "node-1", covering.StartsAt.Add(-time.Second), false},
		{"after end", []Window{covering}, "node-1", covering.EndsAt.Add(time.Second), false},
		{"other host", []Window{covering}, "node-2", testNow, false},
		{"one of many", []Window{
			storedWindow("node-2", testNow.Add(-time.Hour), testNow.Add(time.Hour), ""),
			covering,
		}, "node-1", testNow, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Active(tc.windows, tc.hostID, tc.at); got != tc.want {
				t.Fatalf("Active = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestActiveHosts(t *testing.T) {
	coveringA := storedWindow("node-a", testNow.Add(-time.Hour), testNow.Add(time.Hour), "")
	overlappingA := storedWindow("node-a", testNow.Add(-30*time.Minute), testNow.Add(30*time.Minute), "second")
	coveringB := storedWindow("node-b", testNow, testNow.Add(time.Hour), "")
	expired := storedWindow("node-c", testNow.Add(-2*time.Hour), testNow.Add(-time.Hour), "")
	future := storedWindow("node-d", testNow.Add(time.Hour), testNow.Add(2*time.Hour), "")

	cases := []struct {
		name    string
		windows []Window
		at      time.Time
		want    []string
	}{
		{"empty", nil, testNow, []string{}},
		{"overlapping windows for one host count once", []Window{coveringA, overlappingA, coveringB}, testNow, []string{"node-a", "node-b"}},
		{"sorted regardless of input order", []Window{coveringB, coveringA}, testNow, []string{"node-a", "node-b"}},
		{"expired and future windows excluded", []Window{expired, future}, testNow, []string{}},
		{"startsAt exactly at is active", []Window{{HostID: "x", StartsAt: testNow, EndsAt: testNow.Add(time.Hour)}}, testNow, []string{"x"}},
		{"endsAt exactly at is exclusive", []Window{{HostID: "x", StartsAt: testNow.Add(-time.Hour), EndsAt: testNow}}, testNow, []string{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ActiveHosts(tc.windows, tc.at)
			if got == nil {
				t.Fatal("ActiveHosts = nil, want an empty list")
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("ActiveHosts = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestLoadWindows(t *testing.T) {
	covering := storedWindow("node-a", testNow.Add(-time.Hour), testNow.Add(time.Hour), "")
	expired := storedWindow("old", testNow.Add(-2*time.Hour), testNow.Add(-time.Hour), "")
	future := storedWindow("later", testNow.Add(time.Hour), testNow.Add(2*time.Hour), "")

	// One valid JSON entry next to junk: only the valid one survives.
	mixedEntry := map[string]any{
		"hostId":   "node-b",
		"startsAt": covering.StartsAt.Format(time.RFC3339),
		"endsAt":   covering.EndsAt.Format(time.RFC3339),
	}
	mixedWant := Window{HostID: "node-b", StartsAt: covering.StartsAt, EndsAt: covering.EndsAt}
	mixedWant.ID = windowID(mixedWant.HostID, mixedWant.EndsAt, "")

	cases := []struct {
		name     string
		settings Settings
		want     []Window
		wantErr  string
	}{
		{"nil settings", nil, []Window{}, ""},
		{"empty store", &fakeSettings{}, []Window{}, ""},
		{"stored windows are not pruned", &fakeSettings{values: map[string]any{windowsSettingsKey: []Window{expired, future, covering}}}, []Window{expired, future, covering}, ""},
		{"wrong type", &fakeSettings{values: map[string]any{windowsSettingsKey: "not an array"}}, []Window{}, ""},
		{"invalid entry among valid ones", &fakeSettings{values: map[string]any{windowsSettingsKey: []any{mixedEntry, "junk", 42.0}}}, []Window{mixedWant}, ""},
		{"load error", &fakeSettings{loadErr: errors.New("db gone")}, nil, "db gone"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := LoadWindows(tc.settings)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("LoadWindows = %v, want an error containing %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("LoadWindows: %v", err)
			}
			if got == nil {
				t.Fatal("LoadWindows = nil, want an empty list")
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("LoadWindows = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestWindowIDDeterministic(t *testing.T) {
	endsAt := testNow.Add(2 * time.Hour)
	id := windowID("node-1", endsAt, "maintenance")
	if len(id) != 12 {
		t.Fatalf("id = %q, want 12 characters", id)
	}
	if _, err := hex.DecodeString(id); err != nil {
		t.Fatalf("id = %q is not hex: %v", id, err)
	}
	if got := windowID("node-1", endsAt, "maintenance"); got != id {
		t.Fatalf("same inputs = %q, want stable %q", got, id)
	}
	// The same instant in another zone hashes the same.
	otherZone := endsAt.In(time.FixedZone("plus-one", 3600))
	if got := windowID("node-1", otherZone, "maintenance"); got != id {
		t.Fatalf("same instant in another zone = %q, want %q", got, id)
	}
	for name, other := range map[string]string{
		"host":   windowID("node-2", endsAt, "maintenance"),
		"end":    windowID("node-1", endsAt.Add(time.Minute), "maintenance"),
		"reason": windowID("node-1", endsAt, "other"),
	} {
		if other == id {
			t.Fatalf("a different %s produced the same id %q", name, id)
		}
	}
}

func TestWindowRequestValidation(t *testing.T) {
	hours := func(offset time.Duration) string { return testNow.Add(offset).Format(time.RFC3339) }
	cases := []struct {
		name    string
		request windowRequest
		want    string // offending field, empty when valid
	}{
		{"blank host", windowRequest{HostID: "  "}, "hostId"},
		{"missing host", windowRequest{}, "hostId"},
		{"long reason", windowRequest{HostID: "node-1", Reason: strings.Repeat("r", MaxReason+1)}, "reason"},
		{"max reason", windowRequest{HostID: "node-1", Reason: strings.Repeat("r", MaxReason)}, ""},
		{"bad startsAt", windowRequest{HostID: "node-1", StartsAt: "tomorrow"}, "startsAt"},
		{"startsAt after endsAt", windowRequest{HostID: "node-1", StartsAt: hours(2 * time.Hour), EndsAt: hours(time.Hour)}, "startsAt"},
		{"both duration and endsAt", windowRequest{HostID: "node-1", DurationMinutes: intPtr(30), EndsAt: hours(time.Hour)}, "mutually exclusive"},
		{"zero duration", windowRequest{HostID: "node-1", DurationMinutes: intPtr(0)}, "durationMinutes"},
		{"negative duration", windowRequest{HostID: "node-1", DurationMinutes: intPtr(-5)}, "durationMinutes"},
		{"duration over max", windowRequest{HostID: "node-1", DurationMinutes: intPtr(43201)}, "durationMinutes"},
		{"max duration", windowRequest{HostID: "node-1", DurationMinutes: intPtr(43200)}, ""},
		{"past endsAt", windowRequest{HostID: "node-1", EndsAt: hours(-time.Minute)}, "endsAt"},
		{"now endsAt", windowRequest{HostID: "node-1", EndsAt: testNow.Format(time.RFC3339)}, "endsAt"},
		{"endsAt too far", windowRequest{HostID: "node-1", EndsAt: hours(MaxDuration + time.Minute)}, "endsAt"},
		{"max endsAt", windowRequest{HostID: "node-1", EndsAt: hours(MaxDuration)}, ""},
		{"bad endsAt", windowRequest{HostID: "node-1", EndsAt: "tomorrow"}, "endsAt"},
		{"default", windowRequest{HostID: "node-1"}, ""},
		{"explicit", windowRequest{HostID: "node-1", StartsAt: hours(-time.Hour), EndsAt: hours(time.Hour)}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			window, err := tc.request.window(testNow)
			if tc.want == "" {
				if err != nil {
					t.Fatalf("window = %v, want nil", err)
				}
				if !window.Created.Equal(testNow) || window.HostID != "node-1" {
					t.Fatalf("window = %+v, want host node-1 created at testNow", window)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("window = %v, want an error naming %q", err, tc.want)
			}
		})
	}
}

func TestWindowRequestDefaults(t *testing.T) {
	window, err := (windowRequest{HostID: " node-1 ", Reason: " upgrade "}).window(testNow)
	if err != nil {
		t.Fatalf("window: %v", err)
	}
	if window.HostID != "node-1" || window.Reason != "upgrade" {
		t.Fatalf("window = %+v, want trimmed host and reason", window)
	}
	if !window.StartsAt.Equal(testNow) || !window.EndsAt.Equal(testNow.Add(DefaultDuration)) {
		t.Fatalf("span = %s..%s, want now..now+%s", window.StartsAt, window.EndsAt, DefaultDuration)
	}
	if want := windowID("node-1", testNow.Add(DefaultDuration), "upgrade"); window.ID != want {
		t.Fatalf("id = %q, want %q", window.ID, want)
	}
}

func TestWindowRequestDurationIsFromStart(t *testing.T) {
	startsAt := testNow.Add(time.Hour)
	window, err := (windowRequest{HostID: "node-1", DurationMinutes: intPtr(90), StartsAt: startsAt.Format(time.RFC3339)}).window(testNow)
	if err != nil {
		t.Fatalf("window: %v", err)
	}
	if !window.StartsAt.Equal(startsAt) || !window.EndsAt.Equal(startsAt.Add(90*time.Minute)) {
		t.Fatalf("span = %s..%s, want %s..%s", window.StartsAt, window.EndsAt, startsAt, startsAt.Add(90*time.Minute))
	}
}

func TestDecodeWindows(t *testing.T) {
	good := storedWindow("node-1", testNow, testNow.Add(time.Hour), "why")
	corrupt := good
	corrupt.ID = "stale"
	jsonEntries := []any{
		map[string]any{
			"hostId": "node-1", "startsAt": good.StartsAt.Format(time.RFC3339),
			"endsAt": good.EndsAt.Format(time.RFC3339), "reason": "why", "created": good.Created.Format(time.RFC3339),
		},
		"junk",
		42.0,
		map[string]any{"hostId": "  ", "startsAt": good.StartsAt.Format(time.RFC3339), "endsAt": good.EndsAt.Format(time.RFC3339)},
		map[string]any{"hostId": "node-2", "endsAt": good.EndsAt.Format(time.RFC3339)},
		map[string]any{"hostId": "node-3", "startsAt": good.EndsAt.Format(time.RFC3339), "endsAt": good.StartsAt.Format(time.RFC3339)},
		map[string]any{"hostId": "node-4", "startsAt": good.StartsAt.Format(time.RFC3339), "endsAt": good.EndsAt.Format(time.RFC3339), "reason": strings.Repeat("r", MaxReason+1)},
	}
	cases := []struct {
		name   string
		stored any
		want   []Window
	}{
		{"nil", nil, []Window{}},
		{"typed slice", []Window{corrupt}, []Window{good}},
		{"json objects", jsonEntries, []Window{good}},
		{"wrong type", 42.0, []Window{}},
		{"not an array", "not json", []Window{}},
		{"unmarshalable", make(chan int), []Window{}},
		{"empty array", []Window{}, []Window{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := decodeWindows(tc.stored)
			if got == nil {
				t.Fatalf("decodeWindows = nil, want an empty list")
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("decodeWindows = %+v, want %+v", got, tc.want)
			}
			// A stored typo in the ID is re-derived, never trusted.
			for _, window := range got {
				if want := windowID(window.HostID, window.EndsAt, window.Reason); window.ID != want {
					t.Fatalf("id = %q, want re-derived %q", window.ID, want)
				}
			}
		})
	}
}

func TestPruneExpired(t *testing.T) {
	expired := storedWindow("a", testNow.Add(-2*time.Hour), testNow.Add(-time.Hour), "")
	ending := storedWindow("b", testNow.Add(-time.Hour), testNow, "")
	active := storedWindow("c", testNow, testNow.Add(time.Hour), "")
	input := []Window{expired, ending, active}

	got := pruneExpired(input, testNow)
	if len(got) != 1 || got[0].ID != active.ID {
		t.Fatalf("pruneExpired = %+v, want only the active window", got)
	}
	if !reflect.DeepEqual(input, []Window{expired, ending, active}) {
		t.Fatalf("pruneExpired mutated its input: %+v", input)
	}
	if got := pruneExpired(nil, testNow); len(got) != 0 {
		t.Fatalf("pruneExpired(nil) = %v, want an empty list", got)
	}
}

func TestSortWindows(t *testing.T) {
	later := storedWindow("node-1", testNow, testNow.Add(2*time.Hour), "later")
	hostB := storedWindow("node-b", testNow, testNow.Add(time.Hour), "")
	hostA2 := storedWindow("node-a", testNow, testNow.Add(time.Hour), "second")
	hostA1 := storedWindow("node-a", testNow, testNow.Add(time.Hour), "first")
	if hostA1.ID > hostA2.ID {
		hostA1, hostA2 = hostA2, hostA1
	}

	windows := []Window{later, hostB, hostA2, hostA1}
	sortWindows(windows)
	want := []Window{hostA1, hostA2, hostB, later}
	for i := range want {
		if windows[i].ID != want[i].ID {
			t.Fatalf("order[%d] = %+v, want %+v", i, windows[i], want[i])
		}
	}
}

func TestWindowJSON(t *testing.T) {
	full := Window{ID: "abc", HostID: "node-1", StartsAt: testNow, EndsAt: testNow.Add(time.Hour), Reason: "why", Created: testNow}
	encoded, err := json.Marshal(full)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	for _, field := range []string{`"hostId":"node-1"`, `"reason":"why"`, `"startsAt"`, `"endsAt"`, `"created"`} {
		if !strings.Contains(string(encoded), field) {
			t.Fatalf("%s misses %s", encoded, field)
		}
	}
	minimal := Window{ID: "abc", HostID: "node-1", StartsAt: testNow, EndsAt: testNow.Add(time.Hour), Created: testNow}
	encoded, err = json.Marshal(minimal)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if strings.Contains(string(encoded), "reason") {
		t.Fatalf("%s carries an empty reason", encoded)
	}
	var decoded Window
	if err := json.Unmarshal(encoded, &decoded); err != nil || !decoded.EndsAt.Equal(minimal.EndsAt) {
		t.Fatalf("round trip = %+v, %v", decoded, err)
	}
}

func TestRegisterNilGuards(t *testing.T) {
	var nilAPI *API
	nilAPI.Register(http.NewServeMux())
	(&API{}).Register(nil)
}
