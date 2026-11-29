package discordsignup

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/bwmarrin/discordgo"
	"github.com/kayushkin/llm-bridge/servicesettings"
)

func presenceRows(t *testing.T, store *Store, filter PresenceChangeFilter) []PresenceChange {
	t.Helper()
	changes, err := store.PresenceChanges(filter)
	if err != nil {
		t.Fatal(err)
	}
	return changes
}

func TestAPresenceUpdateIsKeptOnlyWhenTheStatusChanged(t *testing.T) {
	store := testStore(t)
	steps := []struct {
		observation PresenceObservation
		at          int64
		wantWritten bool
	}{
		{PresenceObservation{GuildID: "g1", DiscordUserID: "u1", Status: "online", MobileStatus: "online"}, 100, true},
		// What someone is playing changed: the same status arrives again.
		{PresenceObservation{GuildID: "g1", DiscordUserID: "u1", Status: "online", MobileStatus: "online"}, 110, false},
		// A second client connected: the overall status is the same, the clients are not.
		{PresenceObservation{GuildID: "g1", DiscordUserID: "u1", Status: "online", MobileStatus: "online", DesktopStatus: "idle"}, 120, true},
		{PresenceObservation{GuildID: "g1", DiscordUserID: "u1", Status: "offline"}, 130, true},
		{PresenceObservation{GuildID: "g1", DiscordUserID: "u1", Status: "offline"}, 140, false},
		// The same person in another server has a record of their own.
		{PresenceObservation{GuildID: "g2", DiscordUserID: "u1", Status: "offline"}, 150, true},
	}
	for index, step := range steps {
		written, err := store.RecordPresenceUpdate(step.observation, step.at)
		if err != nil {
			t.Fatalf("step %d: %v", index, err)
		}
		if written != step.wantWritten {
			t.Errorf("step %d: written = %v, want %v", index, written, step.wantWritten)
		}
	}
	rows := presenceRows(t, store, PresenceChangeFilter{GuildID: "g1"})
	if len(rows) != 3 {
		t.Fatalf("g1 has %d rows, want 3: %+v", len(rows), rows)
	}
	second := rows[1]
	if second.Status != "online" || second.DesktopStatus != "idle" || second.MobileStatus != "online" ||
		second.WebStatus != "" || second.Source != PresenceSourceUpdate || second.ObservedAt != 120 {
		t.Errorf("second row = %+v", second)
	}
}

func TestAPresenceWithNoUserOrNoStatusIsRefused(t *testing.T) {
	store := testStore(t)
	for _, observation := range []PresenceObservation{
		{GuildID: "g1", Status: "online"},
		{DiscordUserID: "u1", Status: "online"},
		{GuildID: "g1", DiscordUserID: "u1"},
	} {
		if written, err := store.RecordPresenceUpdate(observation, 100); err == nil || written {
			t.Errorf("%+v was accepted (written=%v)", observation, written)
		}
	}
	if rows := presenceRows(t, store, PresenceChangeFilter{}); len(rows) != 0 {
		t.Errorf("refused presences left %d rows", len(rows))
	}
}

func TestASnapshotMarksMembersWhoLeftWhileNothingListened(t *testing.T) {
	store := testStore(t)
	for _, observation := range []PresenceObservation{
		{GuildID: "g1", DiscordUserID: "stayed", Status: "online", DesktopStatus: "online"},
		{GuildID: "g1", DiscordUserID: "left", Status: "idle", MobileStatus: "idle"},
		{GuildID: "g1", DiscordUserID: "already-offline", Status: "offline"},
		{GuildID: "g1", DiscordUserID: "changed", Status: "online", WebStatus: "online"},
		{GuildID: "g2", DiscordUserID: "other-server", Status: "online"},
	} {
		if _, err := store.RecordPresenceUpdate(observation, 100); err != nil {
			t.Fatal(err)
		}
	}
	written, err := store.RecordPresenceSnapshot("g1", []PresenceObservation{
		{GuildID: "g1", DiscordUserID: "stayed", Status: "online", DesktopStatus: "online"},
		{GuildID: "g1", DiscordUserID: "changed", Status: "dnd", WebStatus: "dnd"},
		{GuildID: "g1", DiscordUserID: "arrived", Status: "online", MobileStatus: "online"},
	}, 200)
	if err != nil {
		t.Fatal(err)
	}
	if written != 3 {
		t.Errorf("snapshot wrote %d rows, want 3 (left, changed, arrived)", written)
	}
	got := map[string]PresenceChange{}
	for _, row := range presenceRows(t, store, PresenceChangeFilter{After: 200}) {
		got[row.GuildID+"/"+row.DiscordUserID] = row
	}
	want := map[string]string{"g1/left": "offline", "g1/changed": "dnd", "g1/arrived": "online"}
	if len(got) != len(want) {
		t.Fatalf("snapshot rows = %+v, want one each for %v", got, want)
	}
	for key, status := range want {
		row, found := got[key]
		if !found || row.Status != status || row.Source != PresenceSourceGuildSnapshot || row.ObservedAt != 200 {
			t.Errorf("%s = %+v (found %v), want status %q from a snapshot at 200", key, row, found, status)
		}
	}
	if row := got["g1/left"]; row.MobileStatus != "" {
		t.Errorf("a member marked offline kept a client status: %+v", row)
	}

	// The same snapshot again changes nothing.
	again, err := store.RecordPresenceSnapshot("g1", []PresenceObservation{
		{GuildID: "g1", DiscordUserID: "stayed", Status: "online", DesktopStatus: "online"},
		{GuildID: "g1", DiscordUserID: "changed", Status: "dnd", WebStatus: "dnd"},
		{GuildID: "g1", DiscordUserID: "arrived", Status: "online", MobileStatus: "online"},
	}, 300)
	if err != nil || again != 0 {
		t.Errorf("a repeated snapshot wrote %d rows (%v), want 0", again, err)
	}
}

func TestASnapshotForAnotherServerIsRefusedWhole(t *testing.T) {
	store := testStore(t)
	_, err := store.RecordPresenceSnapshot("g1", []PresenceObservation{
		{GuildID: "g1", DiscordUserID: "u1", Status: "online"},
		{GuildID: "g2", DiscordUserID: "u2", Status: "online"},
	}, 100)
	if err == nil {
		t.Fatal("a snapshot holding another server's member was accepted")
	}
	if rows := presenceRows(t, store, PresenceChangeFilter{}); len(rows) != 0 {
		t.Errorf("a refused snapshot left %d rows", len(rows))
	}
}

func TestGuildPresenceAtGivesEachMembersStatusAtThatTime(t *testing.T) {
	store := testStore(t)
	if err := store.RecordMemberName("g1", "u1", "Robin"); err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		userID, status string
		at             int64
	}{
		{"u1", "online", 100}, {"u2", "idle", 150}, {"u1", "offline", 200}, {"u2", "online", 300},
	} {
		if _, err := store.RecordPresenceUpdate(PresenceObservation{GuildID: "g1", DiscordUserID: step.userID, Status: step.status}, step.at); err != nil {
			t.Fatal(err)
		}
	}
	cases := []struct {
		at   int64
		want map[string]string
	}{
		{99, map[string]string{}},
		{100, map[string]string{"u1": "online"}},
		{199, map[string]string{"u1": "online", "u2": "idle"}},
		{250, map[string]string{"u1": "offline", "u2": "idle"}},
		{999, map[string]string{"u1": "offline", "u2": "online"}},
	}
	for _, testCase := range cases {
		members, err := store.GuildPresenceAt("g1", testCase.at)
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]string{}
		for _, member := range members {
			got[member.DiscordUserID] = member.Status
			if member.DiscordUserID == "u1" && member.MemberDisplayName != "Robin" {
				t.Errorf("at %d: u1's display name = %q, want Robin", testCase.at, member.MemberDisplayName)
			}
		}
		if len(got) != len(testCase.want) {
			t.Errorf("at %d: got %v, want %v", testCase.at, got, testCase.want)
			continue
		}
		for userID, status := range testCase.want {
			if got[userID] != status {
				t.Errorf("at %d: %s = %q, want %q", testCase.at, userID, got[userID], status)
			}
		}
	}
}

func TestTheGatewayRecordsPresenceOnlyWhenSwitchedOn(t *testing.T) {
	token := func() (string, error) { return "not-a-real-token", nil }

	off := NewServer(testStore(t), nil, nil)
	listener, err := NewGatewayListener(off, token, func() {})
	if err != nil {
		t.Fatal(err)
	}
	if listener.session.Identify.Intents&discordgo.IntentGuildPresences != 0 {
		t.Error("with recording off, the gateway asked for GUILD_PRESENCES")
	}
	listener.onGuildCreate(nil, &discordgo.GuildCreate{Guild: &discordgo.Guild{ID: "g1", Name: "One",
		Presences: []*discordgo.Presence{{User: &discordgo.User{ID: "u1"}, Status: discordgo.StatusOnline}}}})
	if rows := presenceRows(t, off.store, PresenceChangeFilter{}); len(rows) != 0 {
		t.Errorf("with recording off, a GUILD_CREATE wrote %d presence rows", len(rows))
	}

	on := NewServer(testStore(t), nil, nil)
	on.EnablePresenceRecording()
	listener, err = NewGatewayListener(on, token, func() {})
	if err != nil {
		t.Fatal(err)
	}
	if listener.session.Identify.Intents&discordgo.IntentGuildPresences == 0 {
		t.Error("with recording on, the gateway did not ask for GUILD_PRESENCES")
	}
	listener.recordGuildPresences("g1", []*discordgo.Presence{
		{User: &discordgo.User{ID: "u1"}, Status: discordgo.StatusOnline,
			ClientStatus: discordgo.ClientStatus{Mobile: discordgo.StatusOnline}},
		nil,
	})
	listener.onPresenceUpdate(nil, &discordgo.PresenceUpdate{GuildID: "g1", Presence: discordgo.Presence{
		User: &discordgo.User{ID: "u1"}, Status: discordgo.StatusIdle,
		ClientStatus: discordgo.ClientStatus{Mobile: discordgo.StatusIdle},
		Activities:   []*discordgo.Activity{{Name: "a game nobody should see recorded"}},
	}})
	// A presence with no user is logged and dropped, not stored.
	listener.onPresenceUpdate(nil, &discordgo.PresenceUpdate{GuildID: "g1", Presence: discordgo.Presence{Status: discordgo.StatusOnline}})

	rows := presenceRows(t, on.store, PresenceChangeFilter{})
	if len(rows) != 2 {
		t.Fatalf("recorded %d rows, want 2: %+v", len(rows), rows)
	}
	if rows[0].Source != PresenceSourceGuildSnapshot || rows[0].Status != "online" || rows[0].MobileStatus != "online" {
		t.Errorf("snapshot row = %+v", rows[0])
	}
	if rows[1].Source != PresenceSourceUpdate || rows[1].Status != "idle" || rows[1].MobileStatus != "idle" || rows[1].DesktopStatus != "" {
		t.Errorf("update row = %+v", rows[1])
	}
}

func TestThePresenceRoutes(t *testing.T) {
	store := testStore(t)
	server := NewServer(store, nil, nil)
	server.EnablePresenceRecording()
	mux := http.NewServeMux()
	server.RegisterHandlers(mux)
	for _, step := range []struct {
		guildID, userID, status string
		at                      int64
	}{
		{"g1", "u1", "online", 100}, {"g1", "u2", "idle", 150}, {"g2", "u1", "online", 160}, {"g1", "u1", "offline", 200},
	} {
		if _, err := store.RecordPresenceUpdate(PresenceObservation{GuildID: step.guildID, DiscordUserID: step.userID, Status: step.status}, step.at); err != nil {
			t.Fatal(err)
		}
	}
	get := func(path string, wantStatus int) map[string]json.RawMessage {
		t.Helper()
		recorder := httptest.NewRecorder()
		mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, path, nil))
		if recorder.Code != wantStatus {
			t.Fatalf("GET %s = %d, want %d: %s", path, recorder.Code, wantStatus, recorder.Body.String())
		}
		var body map[string]json.RawMessage
		if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		return body
	}
	countChanges := func(path string) int {
		t.Helper()
		body := get(path, http.StatusOK)
		if string(body["recording_enabled"]) != "true" {
			t.Errorf("GET %s: recording_enabled = %s", path, body["recording_enabled"])
		}
		var changes []PresenceChange
		if err := json.Unmarshal(body["presence_changes"], &changes); err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		return len(changes)
	}
	for path, want := range map[string]int{
		"/api/presence-changes":                                   4,
		"/api/presence-changes?guild_id=g1":                       3,
		"/api/presence-changes?discord_user_id=u1":                3,
		"/api/presence-changes?guild_id=g1&discord_user_id=u1":    2,
		"/api/presence-changes?after=150&before=200":              2,
		"/api/presence-changes?limit=1":                           1,
		"/api/presence-changes?guild_id=a-server-nobody-recorded": 0,
	} {
		if got := countChanges(path); got != want {
			t.Errorf("GET %s listed %d changes, want %d", path, got, want)
		}
	}
	for _, path := range []string{
		"/api/presence-changes?limit=0", "/api/presence-changes?limit=many", "/api/presence-changes?limit=5001",
		"/api/presence-changes?after=yesterday", "/api/presence-changes?before=-1", "/api/guilds/g1/presence?at=noon",
	} {
		if body := get(path, http.StatusBadRequest); len(body["error"]) == 0 {
			t.Errorf("GET %s: no error text", path)
		}
	}

	body := get("/api/guilds/g1/presence?at=180", http.StatusOK)
	var members []PresenceChange
	if err := json.Unmarshal(body["members"], &members); err != nil {
		t.Fatal(err)
	}
	if string(body["at"]) != "180" || len(members) != 2 || members[0].DiscordUserID != "u2" || members[0].Status != "idle" ||
		members[1].DiscordUserID != "u1" || members[1].Status != "online" {
		t.Errorf("presence at 180 = at %s, %+v", body["at"], members)
	}
}

func TestPresenceRecordingIsOffUnlessSet(t *testing.T) {
	unset, err := NewSettingsRegistry(servicesettings.MapEnvironment(nil))
	if err != nil {
		t.Fatal(err)
	}
	if unset.Boolean(SettingPresenceRecordingEnabled) {
		t.Error("presence recording is on with nothing set")
	}
	set, err := NewSettingsRegistry(servicesettings.MapEnvironment(map[string]string{"DISCORD_PRESENCE_RECORDING_ENABLED": "true"}))
	if err != nil {
		t.Fatal(err)
	}
	if !set.Boolean(SettingPresenceRecordingEnabled) {
		t.Error("DISCORD_PRESENCE_RECORDING_ENABLED=true did not switch recording on")
	}
}
