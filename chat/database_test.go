package chat

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"waddleby.local/waddleby/content"
	"waddleby.local/waddleby/telemetry"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Only deploy/chat-test.sh enables this against its disposable database.
func CheckDatabase(t *testing.T, handler func(*Store, string) http.Handler, checkWorker func(*testing.T, *Store, *Store)) {
	ctx, db := disposableChat(t)
	policy, _ := NewSchedulePolicy("UTC", "22:00-07:00", true, true)
	store := Store{db: db, schedule: policy, Metrics: telemetry.New("worker", io.Discard)}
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
	server := httptest.NewServer(handler(&store, strings.Repeat("a", 64)))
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
	checkMemory(t, ctx, &store, server, initial.ChatID)
	checkWorkspace(t, ctx, &store, initial.ChatID)
	t.Run("acknowledgements", func(t *testing.T) { checkReconciliation(t, testWindow(t), &store) })
	t.Run("refusal_recovery", func(t *testing.T) { checkRefusalRecovery(t, testWindow(t), &store) })
	t.Run("retry_policy", func(t *testing.T) { checkRetryPolicy(t, testWindow(t), &store) })
	t.Run("nats", func(t *testing.T) { checkBus(t, testWindow(t), &store) })
	t.Run("worker", func(t *testing.T) { checkWorker(t, &store, NewStore(db, policy, nil)) })
	t.Run("topic turns", func(t *testing.T) {
		checkTopicTurns(t, testWindow(t), &store, initial.ChatID)
	})
	t.Run("connectors", func(t *testing.T) { checkConnectors(t, testWindow(t), &store, initial.ChatID) })
	t.Run("pending", func(t *testing.T) { checkDecisionPages(t, testWindow(t), &store, initial.ChatID) })
	t.Run("booking findings", func(t *testing.T) { checkFindings(t, testWindow(t), &store, initial.ChatID) })
	t.Run("coverage", func(t *testing.T) { checkCoverage(t, testWindow(t), &store) })
	t.Run("screening replay", func(t *testing.T) { checkScreeningReplay(t, testWindow(t), &store) })
	t.Run("mixed sources", func(t *testing.T) { checkMixedSources(t, testWindow(t), &store) })
	t.Run("investigations", func(t *testing.T) { checkInvestigations(t, testWindow(t), &store, initial.ChatID) })
	t.Run("roles", func(t *testing.T) { checkRoles(t, testWindow(t), &store, initial.ChatID) })
	t.Run("attachments", func(t *testing.T) { checkFiles(workspaceFixture{t, testWindow(t), &store, initial.ChatID}) })
	t.Run("connection_status", func(t *testing.T) {
		checkConnectionStatus(t, workspaceFixture{t, testWindow(t), &store, initial.ChatID})
	})
	t.Run("usage", func(t *testing.T) { checkUsage(t, testWindow(t), &store, server) })
	t.Run("relationships", func(t *testing.T) { checkLinks(workspaceFixture{t, testWindow(t), &store, initial.ChatID}) })
	t.Run("routines", func(t *testing.T) { checkRoutines(workspaceFixture{t, testWindow(t), &store, initial.ChatID}) })
	t.Run("patterns", func(t *testing.T) { checkPatterns(workspaceFixture{t, testWindow(t), &store, initial.ChatID}) })
	t.Run("plans", func(t *testing.T) { checkPlans(workspaceFixture{t, testWindow(t), &store, initial.ChatID}) })
	t.Run("commitments", func(t *testing.T) { checkCommitments(workspaceFixture{t, testWindow(t), &store, initial.ChatID}) })

}

func withoutWorkspace(history []line) []line {
	return slices.DeleteFunc(slices.Clone(history), func(l line) bool { return l.Author == "workspace" })
}

func (s *Store) claim(ctx context.Context) (*Job, error) {
	return s.NextJob(ctx, false)
}

// A slow fixture must not spend another scenario's entire timeout.
func testWindow(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	t.Cleanup(cancel)
	return ctx
}

func disposableChat(t *testing.T) (context.Context, *pgxpool.Pool) {
	t.Helper()
	if os.Getenv("WADDLEBY_TEST_DATABASE") != "disposable" {
		t.Skip("run deploy/chat-test.sh")
	}
	ctx := testWindow(t)
	cfg, err := pgxpool.ParseConfig("host=postgres dbname=assistant user=chat_login pool_max_conns=2 sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	if clone := os.Getenv("WADDLEBY_TEST_CLONE"); clone != "" {
		if clone != "fixture_"+strings.TrimSuffix(strings.TrimPrefix(t.Name(), "Test"), "Database") {
			t.Fatal("unexpected test database")
		}
		cfg.ConnConfig.Database = clone
		if err := os.CopyFS(content.Directory, os.DirFS("/seed")); err != nil {
			t.Fatal(err)
		}
	}
	secret, err := os.ReadFile("/run/secrets/chat_db")
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.Password = strings.TrimSpace(string(secret))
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

// Run after the native history checks so new project events cannot
// displace their role fixtures from the bounded Activity window.
func TestProjectLifecycle(t *testing.T) {
	ctx, db := disposableChat(t)
	var main string
	if err := db.QueryRow(ctx, "SELECT id::text FROM topics WHERE is_chat").Scan(&main); err != nil {
		t.Fatal(err)
	}
	store := Store{db: db}
	t.Run("project changes", func(t *testing.T) { checkReplanning(workspaceFixture{t, testWindow(t), &store, main}) })
	t.Run("web monitors", func(t *testing.T) { checkMonitoring(workspaceFixture{t, testWindow(t), &store, main}) })
	t.Run("living documents", func(t *testing.T) { checkEditions(workspaceFixture{t, testWindow(t), &store, main}) })
	t.Run("event plans", func(t *testing.T) { checkSignals(workspaceFixture{t, testWindow(t), &store, main}) })
	t.Run("shortlists", func(t *testing.T) { checkShortlists(workspaceFixture{t, testWindow(t), &store, main}) })
	t.Run("limits", func(t *testing.T) { checkLimits(workspaceFixture{t, testWindow(t), &store, main}) })
	t.Run("opportunities", func(t *testing.T) { checkOpportunities(workspaceFixture{t, testWindow(t), &store, main}) })
	t.Run("costs", func(t *testing.T) { checkProjectBudget(workspaceFixture{t, testWindow(t), &store, main}) })
	t.Run("scenarios", func(t *testing.T) { checkScenarios(workspaceFixture{t, testWindow(t), &store, main}) })
	t.Run("targeted prices", func(t *testing.T) { checkPriceQuestions(workspaceFixture{t, testWindow(t), &store, main}) })
	t.Run("propagation", func(t *testing.T) { checkPropagation(workspaceFixture{t, testWindow(t), &store, main}) })
	t.Run("reviews", func(t *testing.T) { checkReviews(workspaceFixture{t, testWindow(t), &store, main}) })
	t.Run("research ratings", func(t *testing.T) { checkResearchFeedback(workspaceFixture{t, testWindow(t), &store, main}) })
	t.Run("consult project", func(t *testing.T) { checkConsultation(workspaceFixture{t, testWindow(t), &store, main}) })
	t.Run("scoped history", func(t *testing.T) { checkHistoryTools(workspaceFixture{t, testWindow(t), &store, main}) })
	t.Run("dependencies", func(t *testing.T) { checkDependencyReview(workspaceFixture{t, testWindow(t), &store, main}) })
	t.Run("follow through", func(t *testing.T) { checkFollowThrough(workspaceFixture{t, testWindow(t), &store, main}) })
	t.Run("day plan", func(t *testing.T) { checkDayPlan(workspaceFixture{t, testWindow(t), &store, main}) })
	t.Run("personal skills", func(t *testing.T) { checkPersonalSkills(workspaceFixture{t, testWindow(t), &store, main}) })
	t.Run("reply interactions", func(t *testing.T) { checkReplies(workspaceFixture{t, testWindow(t), &store, main}) })
	t.Run("named briefs", func(t *testing.T) { checkBriefPlans(workspaceFixture{t, testWindow(t), &store, main}) })
	t.Run("personal context", func(t *testing.T) { checkPersonalContext(workspaceFixture{t, testWindow(t), &store, main}) })
	t.Run("attention windows", func(t *testing.T) { checkAttention(workspaceFixture{t, testWindow(t), &store, main}) })
	t.Run("report coverage", func(t *testing.T) { checkReportWatch(workspaceFixture{t, testWindow(t), &store, main}) })
	t.Run("two sources", func(t *testing.T) { checkSecondWatch(workspaceFixture{t, testWindow(t), &store, main}) })
	t.Run("assistant identity", func(t *testing.T) { checkIdentity(workspaceFixture{t, testWindow(t), &store, main}) })
	t.Run("routed comparison", func(t *testing.T) { checkMainComparison(workspaceFixture{t, testWindow(t), &store, main}) })
	t.Run("cross topic memory", func(t *testing.T) { checkCrossTopicMemory(workspaceFixture{t, testWindow(t), &store, main}) })
	t.Run("linked accounts", func(t *testing.T) { checkLinkedAccounts(workspaceFixture{t, testWindow(t), &store, main}) })
	t.Run("automatic preferences", func(t *testing.T) { checkAdaptation(workspaceFixture{t, testWindow(t), &store, main}) })
}
