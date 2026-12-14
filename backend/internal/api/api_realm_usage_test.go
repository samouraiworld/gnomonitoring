package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/samouraiworld/gnomonitoring/backend/internal"
	"github.com/samouraiworld/gnomonitoring/backend/internal/database"
	"github.com/samouraiworld/gnomonitoring/backend/internal/gnovalidator"
	"github.com/samouraiworld/gnomonitoring/backend/internal/keycloakauth/kctest"
	"github.com/samouraiworld/gnomonitoring/backend/internal/testoutils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

const (
	ruChain  = "realm-a"
	ruRealm  = "gno.land/r/demo/counter"
	ruNewPkg = "gno.land/r/demo/fresh"
)

// ruNow is the request time of these tests.
var ruNow = time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)

// ruPinClock makes every realmUsageAPI built during the test answer at
// ruNow, including the one the admin caller route builds per request.
// It writes a package variable: a test that calls it must not run in
// parallel with another test of this package.
func ruPinClock(t *testing.T) {
	t.Helper()
	prev := realmUsageNow
	realmUsageNow = func() time.Time { return ruNow }
	t.Cleanup(func() { realmUsageNow = prev })
}

// ruAddresses are every address the seed writes: none may appear in a
// public answer (decision D3).
var ruAddresses = []string{"g1alicecaller", "g1bobcaller", "g1creatoraddr", "g1zedcaller"}

func realmUsageTestChains(t *testing.T) {
	t.Helper()
	oldChains, oldDefault, oldOrigins, oldDev := internal.Config.Chains, internal.Config.DefaultChain, internal.Config.AllowedOrigins, internal.Config.DevMode
	internal.Config.Chains = map[string]*internal.ChainConfig{ruChain: {Enabled: true}, "realm-b": {Enabled: true}}
	internal.Config.DefaultChain = ruChain
	internal.Config.AllowedOrigins = []string{"https://memba.club"}
	internal.Config.DevMode = false
	t.Cleanup(func() {
		internal.Config.Chains, internal.Config.DefaultChain, internal.Config.AllowedOrigins, internal.Config.DevMode = oldChains, oldDefault, oldOrigins, oldDev
	})
}

// seedRealmUsageAPI enables realm usage on ruChain two days ago, stores a
// block yesterday and one today, a block on realm-b, and rolls them up.
func seedRealmUsageAPI(t *testing.T, db *gorm.DB) {
	t.Helper()
	_, err := database.EnableRealmUsageChain(db, ruChain, 50, ruNow.Add(-48*time.Hour))
	require.NoError(t, err)
	call := func(tx, msg int, caller string, ok bool, gas int64, kind string) database.RealmMsg {
		return database.RealmMsg{TxIndex: tx, MsgIndex: msg, MsgType: database.RealmMsgTypeCall, PkgPath: ruRealm,
			Func: "Incr", Caller: caller, Success: ok, GasUsedShare: gas, FeeUgnot: 1, ErrorKind: kind}
	}
	yesterday := call(0, 0, "g1alicecaller", false, 10, "OutOfGasError")
	require.NoError(t, database.StoreRealmUsageBlock(db, ruChain, 100, ruNow.Add(-26*time.Hour), database.RealmUsageRecords{
		Msgs: []database.RealmMsg{yesterday},
	}))
	est := call(0, 0, "g1bobcaller", true, 20, "")
	est.GasEstimated = true
	est2 := call(0, 1, "g1alicecaller", true, 20, "")
	est2.GasEstimated = true
	require.NoError(t, database.StoreRealmUsageBlock(db, ruChain, 200, ruNow.Add(-2*time.Hour), database.RealmUsageRecords{
		Msgs:     []database.RealmMsg{est, est2},
		Storage:  []database.RealmStorageEvent{{TxIndex: 0, PkgPath: ruRealm, BytesDelta: 64, DepositDeltaUgnot: 6}},
		Packages: []database.RealmPackageChange{{PkgPath: ruNewPkg, Change: database.RealmPackageAdded, Creator: "g1creatoraddr", FileCount: 1, SourceBytes: 10}},
	}))
	require.NoError(t, database.StoreRealmUsageBlock(db, "realm-b", 300, ruNow.Add(-time.Hour), database.RealmUsageRecords{
		Msgs: []database.RealmMsg{call(0, 0, "g1zedcaller", true, 999, "")},
	}))
	for _, c := range []string{ruChain, "realm-b"} {
		require.NoError(t, database.RollupRealmUsage(db, c, ruNow, 7))
	}
}

// ruServer returns the public routes, registered as api.go does but
// without the rate limit.
func ruServer(db *gorm.DB) *http.ServeMux {
	mux := http.NewServeMux()
	api := newRealmUsageAPI(db)
	api.now = func() time.Time { return ruNow }
	mux.Handle("/api/realms/top", api.public(api.top))
	mux.Handle("/api/realms/realm", api.public(api.realm))
	mux.Handle("/api/realms/packages", api.public(api.packages))
	mux.Handle("/api/realms/summary", api.public(api.summary))
	return mux
}

func ruGet(t *testing.T, h http.Handler, target string) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, target, nil))
	return w
}

func ruDecode[T any](t *testing.T, w *httptest.ResponseRecorder) T {
	t.Helper()
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Equal(t, "application/json", w.Header().Get("Content-Type"))
	var out T
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out))
	return out
}

var ruPublicRoutes = []string{"/api/realms/top", "/api/realms/realm?path=" + ruRealm, "/api/realms/packages", "/api/realms/summary"}

func withQuery(route, q string) string {
	if strings.Contains(route, "?") {
		return route + "&" + q
	}
	return route + "?" + q
}

func TestRealmUsageAPI_ChainValidation(t *testing.T) {
	realmUsageTestChains(t)
	db := testoutils.NewTestDB(t)
	seedRealmUsageAPI(t, db)
	h := ruServer(db)
	for _, route := range ruPublicRoutes {
		for _, chain := range []string{"unknown", "realm-a;DROP", "REALM-A"} {
			w := ruGet(t, h, withQuery(route, "chain="+url.QueryEscape(chain)))
			assert.Equal(t, http.StatusBadRequest, w.Code, "%s chain=%s", route, chain)
		}
	}
	// No chain: the default chain.
	top := ruDecode[realmTopJSON](t, ruGet(t, h, "/api/realms/top"))
	assert.Equal(t, ruChain, top.ChainID)
	// Each chain sees its own rows only.
	top = ruDecode[realmTopJSON](t, ruGet(t, h, "/api/realms/top?chain=realm-b"))
	require.Len(t, top.Realms, 1)
	assert.Equal(t, int64(999), top.Realms[0].GasUsed)
	top = ruDecode[realmTopJSON](t, ruGet(t, h, "/api/realms/top?chain="+ruChain))
	require.Len(t, top.Realms, 1)
	assert.Equal(t, int64(50), top.Realms[0].GasUsed)
}

func TestRealmUsageAPI_RejectsBadParameters(t *testing.T) {
	realmUsageTestChains(t)
	db := testoutils.NewTestDB(t)
	h := ruServer(db)
	bad := []string{
		"/api/realms/top?period=1y", "/api/realms/top?period=24H", "/api/realms/top?sort=calls%20DESC",
		"/api/realms/top?sort=pkg_path", "/api/realms/top?limit=0", "/api/realms/top?limit=101",
		"/api/realms/top?limit=abc", "/api/realms/top?limit=-1",
		"/api/realms/realm", "/api/realms/realm?path=", "/api/realms/realm?path=gno.land/r/x%27;--",
		"/api/realms/realm?path=%20gno.land/r/x", "/api/realms/realm?path=gno.land/r/x%0a",
		"/api/realms/realm?path=" + strings.Repeat("a", realmMaxPathBytes+1),
		"/api/realms/realm?path=" + ruRealm + "&period=90d",
		"/api/realms/packages?since=-1", "/api/realms/packages?since=abc", "/api/realms/packages?limit=201",
		"/api/realms/summary?period=week",
	}
	for _, target := range bad {
		w := ruGet(t, h, target)
		assert.Equal(t, http.StatusBadRequest, w.Code, target)
	}
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(method, "/api/realms/top", nil))
		assert.Equal(t, http.StatusMethodNotAllowed, w.Code, method)
	}
	r := httptest.NewRequest(http.MethodOptions, "/api/realms/summary", nil)
	r.Header.Set("Origin", "https://memba.club")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	assert.Equal(t, http.StatusNoContent, w.Code)
	assert.Equal(t, "https://memba.club", w.Header().Get("Access-Control-Allow-Origin"))
}

func TestRealmUsageAPI_EmptyData(t *testing.T) {
	realmUsageTestChains(t)
	db := testoutils.NewTestDB(t)
	h := ruServer(db)

	for _, period := range []string{"24h", "7d", "30d"} {
		top := ruDecode[realmTopJSON](t, ruGet(t, h, "/api/realms/top?period="+period))
		assert.NotNil(t, top.Realms)
		assert.Empty(t, top.Realms)
		assert.False(t, top.Coverage.Enabled)
		assert.Nil(t, top.Coverage.FirstEnabledAt)
		assert.NotNil(t, top.Coverage.PartialDays)

		d := ruDecode[realmDetailJSON](t, ruGet(t, h, "/api/realms/realm?path=gno.land/r/none&period="+period))
		assert.Equal(t, "gno.land/r/none", d.Totals.PkgPath)
		assert.Zero(t, d.Totals.Calls)
		assert.Nil(t, d.Totals.FailureRate)
		assert.NotNil(t, d.Series)
		assert.NotNil(t, d.TopFunctions)
		assert.NotNil(t, d.ErrorKinds.Kinds)

		s := ruDecode[realmSummaryJSON](t, ruGet(t, h, "/api/realms/summary?period="+period))
		assert.Zero(t, s.Totals.Calls)
		assert.Zero(t, s.Transactions.Txs)
		assert.Nil(t, s.Transactions.TxFailure)
	}
	p := ruDecode[realmPackagesJSON](t, ruGet(t, h, "/api/realms/packages"))
	assert.NotNil(t, p.Packages)
	assert.Empty(t, p.Packages)
	// The JSON arrays are [] rather than null.
	w := ruGet(t, h, "/api/realms/top")
	assert.Contains(t, w.Body.String(), `"realms":[]`)
}

func TestRealmUsageAPI_Answers(t *testing.T) {
	realmUsageTestChains(t)
	db := testoutils.NewTestDB(t)
	seedRealmUsageAPI(t, db)
	h := ruServer(db)

	// 24h: rolling window over the raw rows, yesterday's block (26 h ago) out.
	top := ruDecode[realmTopJSON](t, ruGet(t, h, "/api/realms/top?period=24h&sort=gas&limit=5"))
	assert.Equal(t, "raw", top.Source)
	assert.Equal(t, ruNow, top.To)
	assert.Equal(t, ruNow.Add(-24*time.Hour), top.From)
	assert.Equal(t, "gas", top.Sort)
	assert.Equal(t, 5, top.Limit)
	require.Len(t, top.Realms, 1)
	r := top.Realms[0]
	assert.Equal(t, int64(2), r.Calls)
	assert.Equal(t, int64(2), r.DistinctCallers)
	assert.Equal(t, int64(40), r.GasUsed)
	assert.Equal(t, int64(40), r.GasEstimated)
	assert.True(t, r.GasIsEstimated)
	require.NotNil(t, r.FailureRate)
	assert.Zero(t, *r.FailureRate)
	assert.True(t, top.Coverage.Enabled)
	assert.False(t, top.Coverage.StartsAfterWindow)

	// 7d: whole UTC days from the daily rows; counting started 2 days ago.
	top = ruDecode[realmTopJSON](t, ruGet(t, h, "/api/realms/top?period=7d"))
	assert.Equal(t, "daily", top.Source)
	assert.Equal(t, time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC), top.From)
	assert.True(t, top.Coverage.StartsAfterWindow)
	assert.Contains(t, top.Coverage.PartialDays, "2026-12-09", "the enable day is partial")
	require.Len(t, top.Realms, 1)
	assert.Equal(t, int64(3), top.Realms[0].Calls)
	assert.Equal(t, int64(1), top.Realms[0].CallsFailed)
	assert.Equal(t, int64(2), top.Realms[0].DistinctCallers)
	assert.InDelta(t, 1.0/3, *top.Realms[0].FailureRate, 1e-9)
	assert.Equal(t, int64(64), top.Realms[0].StorageBytesDelta)

	d := ruDecode[realmDetailJSON](t, ruGet(t, h, "/api/realms/realm?path="+ruRealm+"&period=7d"))
	assert.Equal(t, "day", d.SeriesBucket)
	require.Len(t, d.Series, 2)
	assert.Equal(t, []realmFuncJSON{{Func: "Incr", Calls: 3, Failures: 1}}, d.TopFunctions)
	assert.Equal(t, []realmErrorKindJSON{{ErrorKind: "OutOfGasError", Count: 1}}, d.ErrorKinds.Kinds)
	assert.False(t, d.ErrorKinds.RetentionLimited)
	assert.Equal(t, d.From, d.ErrorKinds.Since)

	d = ruDecode[realmDetailJSON](t, ruGet(t, h, "/api/realms/realm?path="+ruRealm+"&period=24h"))
	assert.Equal(t, "hour", d.SeriesBucket)
	require.Len(t, d.Series, 1)
	assert.Equal(t, time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC), d.Series[0].Bucket)
	assert.Empty(t, d.ErrorKinds.Kinds)

	// 30d: error kinds come from the raw rows only (7 days): said so.
	d = ruDecode[realmDetailJSON](t, ruGet(t, h, "/api/realms/realm?path="+ruRealm+"&period=30d"))
	assert.True(t, d.ErrorKinds.RetentionLimited)
	assert.Equal(t, time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC), d.ErrorKinds.Since)
	assert.Equal(t, int64(1), d.ErrorKinds.Kinds[0].Count)

	s := ruDecode[realmSummaryJSON](t, ruGet(t, h, "/api/realms/summary?period=30d"))
	assert.Equal(t, int64(3), s.Totals.Calls)
	assert.Equal(t, int64(1), s.ActiveRealms)
	assert.Equal(t, int64(2), s.Transactions.Txs)
	assert.Equal(t, int64(1), s.Transactions.TxsFailed)
	assert.True(t, s.Transactions.RetentionLimited)

	p := ruDecode[realmPackagesJSON](t, ruGet(t, h, "/api/realms/packages?since=150"))
	require.Len(t, p.Packages, 1)
	assert.Equal(t, realmPackageJSON{PkgPath: ruNewPkg, Kind: "r", Status: "submitted",
		SubmittedHeight: p.Packages[0].SubmittedHeight, FileCount: 1, SourceBytes: 10}, p.Packages[0])
	assert.Equal(t, int64(200), *p.Packages[0].SubmittedHeight)
	p = ruDecode[realmPackagesJSON](t, ruGet(t, h, "/api/realms/packages?since=201"))
	assert.Empty(t, p.Packages)
}

// Decision D3: no public answer carries a caller address or a package
// creator, whatever the parameters.
func TestRealmUsageAPI_NoAddressInPublicAnswers(t *testing.T) {
	realmUsageTestChains(t)
	db := testoutils.NewTestDB(t)
	seedRealmUsageAPI(t, db)
	h := ruServer(db)
	for _, route := range ruPublicRoutes {
		for _, q := range []string{"period=24h", "period=7d", "period=30d", "sort=callers", "chain=realm-b"} {
			w := ruGet(t, h, withQuery(route, q))
			require.Equal(t, http.StatusOK, w.Code, "%s %s: %s", route, q, w.Body.String())
			body := w.Body.String()
			for _, addr := range ruAddresses {
				assert.NotContains(t, body, addr, "%s %s", route, q)
			}
			assert.NotContains(t, body, `"caller"`, "%s %s", route, q)
			assert.NotContains(t, body, `"creator"`, "%s %s", route, q)
		}
	}
}

// The period must fit the retention of the tables behind the main figures
// (decision D5): a longer period is refused, not answered short.
func TestRealmUsageAPI_RefusesPeriodPastRetention(t *testing.T) {
	realmUsageTestChains(t)
	db := testoutils.NewTestDB(t)
	require.NoError(t, database.SetAdminConfig(db, "realm_usage_retention_raw_days", "3"))
	require.NoError(t, database.SetAdminConfig(db, "realm_usage_retention_detail_days", "10"))
	require.NoError(t, database.SetAdminConfig(db, "realm_usage_retention_daily_days", "400"))
	gnovalidator.LoadThresholds(db)
	t.Cleanup(func() { gnovalidator.LoadThresholds(testoutils.NewTestDB(t)) })
	h := ruServer(db)

	w := ruGet(t, h, "/api/realms/top?period=30d")
	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, w.Body.String(), "10 days")
	assert.Equal(t, http.StatusOK, ruGet(t, h, "/api/realms/top?period=7d").Code)
	assert.Equal(t, http.StatusOK, ruGet(t, h, "/api/realms/top?period=24h").Code)

	// 7d with 3 raw days: answered, error kinds clamped and flagged.
	d := ruDecode[realmDetailJSON](t, ruGet(t, h, "/api/realms/realm?path="+ruRealm+"&period=7d"))
	assert.True(t, d.ErrorKinds.RetentionLimited)
	assert.Equal(t, time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC), d.ErrorKinds.Since)
}

// The public routes go through the public wrapper (rate limit); the caller
// route is not public.
func TestRealmUsageAPI_PublicRegistration(t *testing.T) {
	realmUsageTestChains(t)
	db := testoutils.NewTestDB(t)
	mux := http.NewServeMux()
	limiter, _ := newTestLimiter(1, 1, "")
	var patterns []string
	registerRealmUsageRoutes(func(p string, hf http.HandlerFunc) {
		patterns = append(patterns, p)
		mux.Handle(p, limiter.middleware(hf))
	}, db)
	assert.ElementsMatch(t, []string{"/api/realms/top", "/api/realms/realm", "/api/realms/packages", "/api/realms/summary"}, patterns)

	req := func(target string) int {
		r := httptest.NewRequest(http.MethodGet, target, nil)
		r.RemoteAddr = "203.0.113.7:1"
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w.Code
	}
	assert.Equal(t, http.StatusOK, req("/api/realms/summary"))
	assert.Equal(t, http.StatusTooManyRequests, req("/api/realms/summary"))
	assert.Equal(t, http.StatusNotFound, req("/api/realms/callers"))
}

// GET /admin/realms/callers sits behind the existing admin chain: refused
// without a token and for a non-admin, answered for an admin.
func TestRealmUsageAPI_AdminCallers(t *testing.T) {
	realmUsageTestChains(t)
	ruPinClock(t)
	db := testoutils.NewTestDB(t)
	seedRealmUsageAPI(t, db)
	realm := kctest.NewRealm(t)
	verifier := newTestVerifier(t, realm)
	mux := http.NewServeMux()
	registerAdminRoutes(mux, db, &authSetup{admin: verifier.Middleware, adminRole: keycloakAdminRoleMiddleware})

	call := func(target, token string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, target, nil)
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w
	}
	target := "/admin/realms/callers?chain=" + ruChain + "&path=" + ruRealm + "&period=7d"

	w := call(target, "")
	assert.Equal(t, http.StatusUnauthorized, w.Code)
	assert.NotContains(t, w.Body.String(), "g1alicecaller")
	w = call(target, realm.Token(t, "kc-user", map[string]any{"resource_access": kctest.NonAdminResourceAccess()}))
	assert.Equal(t, http.StatusForbidden, w.Code)
	assert.NotContains(t, w.Body.String(), "g1alicecaller")
	w = call(target, realm.TokenSignedByStranger(t, "kc-admin"))
	assert.Equal(t, http.StatusUnauthorized, w.Code)

	admin := realm.Token(t, "kc-admin", map[string]any{"resource_access": kctest.AdminResourceAccess()})
	out := ruDecode[realmCallersJSON](t, call(target, admin))
	assert.Equal(t, ruRealm, out.PkgPath)
	assert.Equal(t, []realmCallerJSON{{Caller: "g1alicecaller", Calls: 2}, {Caller: "g1bobcaller", Calls: 1}}, out.Callers)

	out = ruDecode[realmCallersJSON](t, call("/admin/realms/callers?chain=realm-b&period=24h", admin))
	assert.Equal(t, []realmCallerJSON{{Caller: "g1zedcaller", Calls: 1}}, out.Callers)

	for _, bad := range []string{"?chain=unknown", "?period=1y", "?limit=0", "?limit=101", "?path=a%20b"} {
		assert.Equal(t, http.StatusBadRequest, call("/admin/realms/callers"+bad, admin).Code, bad)
	}
	// Read-only: any other method falls through to the admin router's 404.
	r := httptest.NewRequest(http.MethodPost, "/admin/realms/callers", nil)
	r.Header.Set("Authorization", "Bearer "+admin)
	w = httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	assert.Equal(t, http.StatusNotFound, w.Code)
}

func TestRealmPackageStatus_LatestChangeWins(t *testing.T) {
	h := func(n int64) *int64 { return &n }
	for _, tc := range []struct {
		p    database.RealmPackage
		want string
	}{
		{database.RealmPackage{SubmittedHeight: h(5)}, "submitted"},
		{database.RealmPackage{SubmittedHeight: h(5), EnabledHeight: h(6)}, "enabled"},
		{database.RealmPackage{SubmittedHeight: h(5), RejectedHeight: h(6)}, "rejected"},
		// Rejected, then submitted again at the same path.
		{database.RealmPackage{SubmittedHeight: h(9), RejectedHeight: h(6)}, "submitted"},
		{database.RealmPackage{SubmittedHeight: h(9), EnabledHeight: h(10), RejectedHeight: h(6)}, "enabled"},
		{database.RealmPackage{EnabledHeight: h(7)}, "enabled"},
		{database.RealmPackage{SubmittedHeight: h(7), EnabledHeight: h(7)}, "enabled"},
	} {
		assert.Equal(t, tc.want, realmPackageStatus(tc.p), "%+v", tc.p)
	}
}

// The public routes share a bounded number of running requests: a request
// that finds no slot before its deadline is answered 503.
func TestRealmUsageAPI_ConcurrencyCap(t *testing.T) {
	realmUsageTestChains(t)
	db := testoutils.NewTestDB(t)
	api := newRealmUsageAPI(db)
	for i := 0; i < realmUsageMaxConcurrent; i++ {
		api.slots <- struct{}{}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	w := httptest.NewRecorder()
	api.public(api.summary).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/realms/summary", nil).WithContext(ctx))
	assert.Equal(t, http.StatusServiceUnavailable, w.Code)

	<-api.slots
	w = httptest.NewRecorder()
	api.public(api.summary).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/realms/summary", nil))
	assert.Equal(t, http.StatusOK, w.Code)
	assert.Len(t, api.slots, realmUsageMaxConcurrent-1, "the slot is released")
}

func TestRealmUsageAPI_CoverageEdges(t *testing.T) {
	realmUsageTestChains(t)
	db := testoutils.NewTestDB(t)
	seedRealmUsageAPI(t, db)
	h := ruServer(db)
	// Pending heights: one 23 h ago (in the 24h window), one 25 h ago (same
	// UTC day as the window start, but before it).
	require.NoError(t, database.MarkRealmUsageBlockPending(db, ruChain, 210, ruNow.Add(-23*time.Hour)))
	require.NoError(t, database.MarkRealmUsageBlockPending(db, ruChain, 205, ruNow.Add(-25*time.Hour)))
	top := ruDecode[realmTopJSON](t, ruGet(t, h, "/api/realms/top?period=24h"))
	assert.Equal(t, int64(1), top.Coverage.PendingHeights)
	assert.False(t, top.Coverage.EndsBeforeWindow)

	require.NoError(t, database.DisableRealmUsageChain(db, ruChain, 220, ruNow.Add(-time.Hour)))
	top = ruDecode[realmTopJSON](t, ruGet(t, h, "/api/realms/top?period=7d"))
	assert.False(t, top.Coverage.Enabled)
	assert.True(t, top.Coverage.EndsBeforeWindow)
	require.NotNil(t, top.Coverage.DisabledAt)
}

// Coverage says when the daily figures lag the stored blocks.
func TestRealmUsageAPI_CoverageFreshness(t *testing.T) {
	realmUsageTestChains(t)
	db := testoutils.NewTestDB(t)
	seedRealmUsageAPI(t, db)
	h := ruServer(db)

	// Rolled up at seed time; today is still queued (not settled).
	top := ruDecode[realmTopJSON](t, ruGet(t, h, "/api/realms/top?period=7d"))
	assert.Empty(t, top.Coverage.UnrolledDays)
	require.NotNil(t, top.Coverage.DailyAsOf)

	// A block on a day never rolled up: that day has no daily figures yet.
	require.NoError(t, database.StoreRealmUsageBlock(db, ruChain, 40, time.Date(2026, 12, 8, 8, 0, 0, 0, time.UTC),
		database.RealmUsageRecords{Msgs: []database.RealmMsg{{MsgType: database.RealmMsgTypeCall, PkgPath: ruRealm, Caller: "g1zedcaller", Success: true}}}))
	top = ruDecode[realmTopJSON](t, ruGet(t, h, "/api/realms/top?period=7d"))
	assert.Equal(t, []string{"2026-12-08"}, top.Coverage.UnrolledDays)
	assert.Nil(t, top.Coverage.DailyAsOf)
}
