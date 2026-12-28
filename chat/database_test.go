package chat

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"waddleby.local/waddleby/content"
	"waddleby.local/waddleby/telemetry"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Only deploy/chat-test.sh enables this against its disposable database.
func CheckDatabase(t *testing.T, handler func(*Store, string) http.Handler) {
	f := disposable(t)
	ctx, db, store := f.ctx, f.store.db, f.store
	if err := store.Ready(ctx); err != nil {
		t.Fatal(err)
	}
	send := func(id, body string) {
		t.Helper()
		if _, err := store.Send(ctx, Command{CommandID: id, Body: body}, ""); err != nil {
			t.Fatal(err)
		}
	}
	const second = "443e2bd1-f485-47e4-9b27-d76e2475ba46"
	server := httptest.NewServer(handler(store, strings.Repeat("a", 64)))
	defer server.Close()
	peer := openFeed(t, server)
	initial, err := store.History(ctx, Window{Limit: 1, Cursor: 1 << 62})
	if err != nil {
		t.Fatal(err)
	}
	retryAcrossTransports(t, ctx, server, peer, initial)
	first, err := store.claim(ctx)
	expectEvent(t, peer, "changed")
	if err != nil || first == nil || !slices.Equal(withoutWorkspace(first.history), []line{{Author: "owner", Body: "One"}}) {
		t.Fatalf("initial claim, history isolation: %v %v", first, err)
	}
	checkActivity(t, ctx, server, "running")
	if other, err := store.claim(ctx); err != nil || other != nil {
		t.Fatal("overlapping claims", err)
	}
	if err := store.finish(ctx, first, "First reply"); err != nil {
		t.Fatal(err)
	}
	expectEvent(t, peer, "changed")
	checkActivity(t, ctx, server, "completed")
	if err := store.finish(ctx, first, "Duplicate"); err == nil {
		t.Fatal("duplicate published")
	}
	send(second, "Two")
	expectEvent(t, peer, "changed")
	next, err := store.claim(ctx)
	expectEvent(t, peer, "changed")
	if err != nil || next == nil || !slices.Equal(withoutWorkspace(next.history), []line{{Author: "owner", Body: "One"}, {Author: "assistant", Body: "First reply"}, {Author: "owner", Body: "Two"}}) {
		t.Fatalf("second history: %v %v", next, err)
	}
	if _, err := db.Exec(ctx, "UPDATE chat_entries SET claimed_at=now()-interval '5 minutes' WHERE state='running'"); err != nil {
		t.Fatal(err)
	}
	if j, err := store.claim(ctx); err != nil || j != nil {
		t.Fatal("replayed expired turn", err)
	}
	expectEvent(t, peer, "changed")
	if err := store.finish(ctx, next, "Late"); err == nil {
		t.Fatal("late reply accepted")
	}
	if _, err := store.Send(ctx, Command{CommandID: second, Body: "Other"}, ""); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	latest, err := store.History(ctx, Window{Limit: 3, Cursor: 1 << 62})
	if err != nil || len(latest.Messages) != 3 {
		t.Fatal(latest, err)
	}
	m := latest.Messages
	if *m[0].State != "completed" || *m[2].State != "failed" || *m[1].ReplyTo != commandID || m[1].Body != "First reply" {
		t.Fatal("bad completion")
	}
	feed, err := store.Activity(ctx)
	if err != nil || len(feed.Activity.Items) != 2 || feed.Activity.Items[0].ID != second || feed.Activity.Items[0].Details == nil ||
		feed.Activity.Items[0].Details.Reason != "lease_expired" || feed.Activity.Items[0].State != "failed" {
		t.Fatal("missing expired turn", feed.Activity, err)
	}
	out := httptest.NewRecorder()
	store.Metrics.Handler().ServeHTTP(out, httptest.NewRequest("GET", "/metrics", nil))
	if !strings.Contains(out.Body.String(), "waddleby_operations_total{operation=\"settlement\",outcome=\"failed\"} 1\n") {
		t.Error("missing lease failure")
	}
	for _, stage := range []string{"clock_wait", "clock_hold"} {
		if !strings.Contains(out.Body.String(), `waddleby_operation_duration_seconds_count{operation="`+stage+`"} `) ||
			!strings.Contains(out.Body.String(), `waddleby_operations_in_flight{operation="`+stage+`"} 0`) {
			t.Errorf("missing or unfinished clock measurement after successful and rejected writes: %s", stage)
		}
	}
	checkMemory(t, ctx, store, server, initial.ChatID)
	checkWorkspace(t, ctx, store, initial.ChatID)
}

func withoutWorkspace(history []line) []line {
	return slices.DeleteFunc(slices.Clone(history), func(l line) bool { return l.Author == "workspace" })
}

func (s *Store) claim(ctx context.Context) (*Job, error) {
	return s.NextJob(ctx, false)
}

// A wall limit only bounds a hang. A shared runner can be slower than a laptop
// by an order of magnitude.
const hang = 3 * time.Minute

func testWindow(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(t.Context(), hang)
	t.Cleanup(cancel)
	return ctx
}

// deploy/chat-test.sh runs every Test…Database against its own copy of a
// migrated database and its own content files. No scenario sees another.
func disposableChat(t *testing.T) (context.Context, *pgxpool.Pool) {
	t.Helper()
	if !strings.HasSuffix(t.Name(), "Database") && t.Name() != "TestAgentWeek" {
		t.Fatal("deploy/chat-test.sh only finds tests that end in Database")
	}
	if os.Getenv("WADDLEBY_TEST_DATABASE") != "disposable" {
		t.Skip("run deploy/chat-test.sh")
	}
	ctx := testWindow(t)
	cfg, err := pgxpool.ParseConfig("host=postgres dbname=assistant user=chat_login pool_max_conns=2 sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	if template := os.Getenv("WADDLEBY_TEST_TEMPLATE"); template != "" {
		cfg.ConnConfig.Database = cloneDatabase(t, ctx, template)
	}
	cfg.ConnConfig.Password = testSecret(t, "chat_db")
	// The role allows eight seconds for a statement and a turn a few seconds
	// to save its result. On a starved runner that ends a healthy scenario.
	cfg.ConnConfig.RuntimeParams["statement_timeout"] = "60s"
	minSave = time.Minute
	db, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	// Most scenarios script a single researcher. TestResearchTeamDatabase
	// switches the team on.
	if _, err := db.Exec(ctx, "UPDATE attention_settings SET research_team=false"); err != nil {
		t.Fatal(err)
	}
	return ctx, db
}

func testSecret(t *testing.T, name string) string {
	t.Helper()
	secret, err := os.ReadFile("/run/secrets/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(secret))
}

func cloneDatabase(t *testing.T, ctx context.Context, template string) string {
	t.Helper()
	cfg, err := pgx.ParseConfig("host=postgres dbname=postgres user=postgres sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Password = testSecret(t, "admin")
	admin, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = admin.Close(ctx) }()
	name := strings.ToLower(t.Name())
	db := pgx.Identifier{name}.Sanitize()
	// A copy has the contents but not the permissions or settings.
	for _, query := range []string{
		"CREATE DATABASE " + db + " TEMPLATE " + pgx.Identifier{template}.Sanitize(),
		"REVOKE ALL ON DATABASE " + db + " FROM PUBLIC",
		"GRANT CONNECT ON DATABASE " + db + " TO chat_login",
		"ALTER DATABASE " + db + " SET search_path TO assistant,public",
	} {
		if _, err := admin.Exec(ctx, query); err != nil {
			t.Fatal(query, err)
		}
	}
	files, err := os.ReadDir(content.Directory)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if err := os.RemoveAll(filepath.Join(content.Directory, f.Name())); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.CopyFS(content.Directory, os.DirFS("/seed")); err != nil {
		t.Fatal(err)
	}
	return name
}

func disposable(t *testing.T) workspaceFixture {
	t.Helper()
	ctx, db := disposableChat(t)
	policy, err := NewSchedulePolicy("UTC", "22:00-07:00", true, true)
	if err != nil {
		t.Fatal(err)
	}
	f := workspaceFixture{t: t, ctx: ctx, store: NewStore(db, policy, nil)}
	f.store.Metrics = telemetry.New("worker", io.Discard)
	if err := db.QueryRow(ctx, "SELECT id::text FROM topics WHERE is_chat").Scan(&f.chat); err != nil {
		t.Fatal(err)
	}
	return f
}

// CheckWorker gives the worker a store of its own, without a link to the writer.
func CheckWorker(t *testing.T, check func(t *testing.T, s, writer *Store)) {
	f := disposable(t)
	check(t, f.store, NewStore(f.store.db, f.store.schedule, nil))
}

func CheckUsage(t *testing.T, handler func(*Store, string) http.Handler) {
	f := disposable(t)
	server := httptest.NewServer(handler(f.store, strings.Repeat("a", 64)))
	defer server.Close()
	checkUsage(t, f.ctx, f.store, server)
}

// Both parts serve the same bus subjects, so they cannot run side by side.
func TestBusDatabase(t *testing.T) {
	f := disposable(t)
	investigationFixture{f}.topic("Night train")
	t.Run("turns", func(t *testing.T) { checkBus(t, testWindow(t), f.store) })
	t.Run("connectors", func(t *testing.T) { checkConnectors(t, testWindow(t), f.store, f.chat) })
}

func TestAcknowledgementsDatabase(t *testing.T) {
	f := disposable(t)
	checkReconciliation(t, f.ctx, f.store)
}

func TestRefusalRecoveryDatabase(t *testing.T) {
	f := disposable(t)
	checkRefusalRecovery(t, f.ctx, f.store)
}

func TestRetryPolicyDatabase(t *testing.T) {
	f := disposable(t)
	checkRetryPolicy(t, f.ctx, f.store)
}

func TestCoverageDatabase(t *testing.T) {
	f := disposable(t)
	checkCoverage(t, f.ctx, f.store)
}

func TestMixedSourcesDatabase(t *testing.T) {
	f := disposable(t)
	checkMixedSources(t, f.ctx, f.store)
}

func TestTopicTurnsDatabase(t *testing.T) {
	f := disposable(t)
	checkTopicTurns(t, f.ctx, f.store, f.chat)
}

func TestBookingFindingsDatabase(t *testing.T) {
	f := disposable(t)
	checkFindings(t, f.ctx, f.store)
}

func TestInvestigationsDatabase(t *testing.T) {
	f := disposable(t)
	checkInvestigations(t, f.ctx, f.store, f.chat)
}

func TestRolesDatabase(t *testing.T) {
	f := disposable(t)
	checkRoles(t, f.ctx, f.store, f.chat)
}

func TestConnectionStatusDatabase(t *testing.T) { checkConnectionStatus(t, disposable(t)) }
func TestAttachmentsDatabase(t *testing.T)      { checkFiles(disposable(t)) }
func TestRelationshipsDatabase(t *testing.T)    { checkLinks(disposable(t)) }
func TestPatternsDatabase(t *testing.T)         { checkPatterns(disposable(t)) }
func TestPlansDatabase(t *testing.T)            { checkPlans(disposable(t)) }
func TestCommitmentsDatabase(t *testing.T)      { checkCommitments(disposable(t)) }
func TestProjectChangesDatabase(t *testing.T)   { checkReplanning(disposable(t)) }
func TestMonitorsDatabase(t *testing.T)         { checkMonitoring(disposable(t)) }
func TestDocumentsDatabase(t *testing.T)        { checkEditions(disposable(t)) }
func TestEventPlansDatabase(t *testing.T)       { checkSignals(disposable(t)) }
func TestLimitsDatabase(t *testing.T)           { checkLimits(disposable(t)) }
func TestCostsDatabase(t *testing.T)            { checkProjectBudget(disposable(t)) }
func TestPropagationDatabase(t *testing.T)      { checkPropagation(disposable(t)) }
func TestReviewsDatabase(t *testing.T)          { checkReviews(disposable(t)) }
func TestConsultationDatabase(t *testing.T)     { checkConsultation(disposable(t)) }
func TestHistoryDatabase(t *testing.T)          { checkHistoryTools(disposable(t)) }
func TestPromptsDatabase(t *testing.T)          { checkPrompts(disposable(t)) }
func TestDayPlanDatabase(t *testing.T)          { checkDayPlan(disposable(t)) }
func TestSkillsDatabase(t *testing.T)           { checkPersonalSkills(disposable(t)) }
func TestRepliesDatabase(t *testing.T)          { checkReplies(disposable(t)) }
func TestBriefPlansDatabase(t *testing.T)       { checkBriefPlans(disposable(t)) }
func TestPersonalContextDatabase(t *testing.T)  { checkPersonalContext(disposable(t)) }
func TestAttentionDatabase(t *testing.T)        { checkAttention(disposable(t)) }
func TestIdentityDatabase(t *testing.T)         { checkIdentity(disposable(t)) }
func TestCrossTopicMemoryDatabase(t *testing.T) { checkCrossTopicMemory(disposable(t)) }
func TestLinkedAccountsDatabase(t *testing.T)   { checkLinkedAccounts(disposable(t)) }
func TestPricesDatabase(t *testing.T)           { checkPriceQuestions(disposable(t)) }
func TestSecondWatchDatabase(t *testing.T)      { checkSecondWatch(disposable(t)) }
