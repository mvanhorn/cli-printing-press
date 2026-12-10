package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestNumericIDRewriteRules(t *testing.T) {
	quoted, err := quoteNumericIDIdent("accounts")
	if err != nil || quoted != `"accounts"` {
		t.Fatalf("quote accounts = %q, %v", quoted, err)
	}
	quoted, err = quoteNumericIDIdent("0")
	if err != nil || quoted != `"0"` {
		t.Fatalf("quote numeric table = %q, %v", quoted, err)
	}
	quoted, err = quoteNumericIDIdent(`bad"name`)
	if err != nil || quoted != `"bad""name"` {
		t.Fatalf("quote embedded quote = %q, %v", quoted, err)
	}
	if _, err := quoteNumericIDIdent(""); err == nil {
		t.Fatal("quote empty succeeded")
	}
	if _, err := quoteNumericIDIdent("bad\x00name"); err == nil {
		t.Fatal("quote NUL succeeded")
	}

	legacy, canonical, numeric, ok := classifyStoredNumericID("accounts", []byte(`{"id":1234567,"name":"rent"}`))
	if !ok || !numeric || legacy != "1.234567e+06" || canonical != "1234567" {
		t.Fatalf("1234567 classify = %q %q numeric=%v ok=%v", legacy, canonical, numeric, ok)
	}
	legacy, canonical, numeric, ok = classifyStoredNumericID("accounts", []byte(`{"id":1000000,"name":"million"}`))
	if !ok || !numeric || legacy != "1e+06" || canonical != "1000000" {
		t.Fatalf("1000000 classify = %q %q numeric=%v ok=%v", legacy, canonical, numeric, ok)
	}
	legacy, canonical, numeric, ok = classifyStoredNumericID("accounts", []byte(`{"id":999999,"name":"small"}`))
	if !ok || numeric || canonical != "999999" {
		t.Fatalf("999999 classify = %q %q numeric=%v ok=%v", legacy, canonical, numeric, ok)
	}
	legacy, canonical, numeric, ok = classifyStoredNumericID("branches", []byte(`{"id":"1e+06","name":"branch"}`))
	if !ok || numeric || canonical != "1e+06" {
		t.Fatalf("string id classify = %q %q numeric=%v ok=%v", legacy, canonical, numeric, ok)
	}
	if _, _, _, ok = classifyStoredNumericID("accounts", []byte(`not-json`)); ok {
		t.Fatal("invalid JSON classified as an object")
	}
	legacy, canonical, numeric, ok = classifyStoredNumericID("accounts", []byte(`{"id":-1234567}`))
	if !ok || !numeric || legacy != "-1.234567e+06" || canonical != "-1234567" {
		t.Fatalf("negative classify = %q %q numeric=%v ok=%v", legacy, canonical, numeric, ok)
	}
	legacy, canonical, numeric, ok = classifyStoredNumericID("accounts", []byte(`{"id":1234567.25}`))
	if !ok || !numeric || legacy != "1.23456725e+06" || canonical != "1234567.25" {
		t.Fatalf("decimal classify = %q %q numeric=%v ok=%v", legacy, canonical, numeric, ok)
	}
	legacy, canonical, numeric, ok = classifyStoredNumericID("accounts", []byte(`{"id":0.000012345}`))
	if !ok || !numeric || legacy != "1.2345e-05" || canonical != "0.000012345" {
		t.Fatalf("tiny classify = %q %q numeric=%v ok=%v", legacy, canonical, numeric, ok)
	}
	legacy, canonical, numeric, ok = classifyStoredNumericID("accounts", []byte(`{"id":9007199254740993}`))
	if !ok || !numeric || legacy != "9.007199254740992e+15" || canonical != "9007199254740993" {
		t.Fatalf("snowflake classify = %q %q numeric=%v ok=%v", legacy, canonical, numeric, ok)
	}
	otherLegacy, otherCanonical, otherNumeric, otherOK := classifyStoredNumericID("widgets", []byte(`{"id":9007199254740992}`))
	if !otherOK || !otherNumeric || otherLegacy != legacy || otherCanonical != "9007199254740992" {
		t.Fatalf("adjacent snowflake classify = %q %q numeric=%v ok=%v", otherLegacy, otherCanonical, otherNumeric, otherOK)
	}

	subs := map[string]string{"2.112150655e+09": "2112150655", "1e+06": "1000000"}
	got, changed := canonicalNumericStorageID("1.234567e+06\x002.112150655e+09", "1.234567e+06", "1234567", subs)
	if !changed || got != "1234567\x002112150655" {
		t.Fatalf("composite storage id = %q changed=%v", got, changed)
	}
	got, changed = canonicalNumericStorageID("1e+06", "", "", subs)
	if changed || got != "1e+06" {
		t.Fatalf("bare id followed a global substitution: %q changed=%v", got, changed)
	}
	got, changed = canonicalNumericStorageID("txn\x001e+06", "", "", subs)
	if !changed || got != "txn\x001000000" {
		t.Fatalf("parent segment = %q changed=%v", got, changed)
	}

	rewritten, changed, err := rewriteParentIDJSON("transactions", `{"id":"1e+06","parent_id":"2.112150655e+09","name":"see+plus"}`, subs)
	if err != nil || !changed {
		t.Fatalf("rewrite string parent: %v changed=%v", err, changed)
	}
	if jsonField(t, rewritten, "id") != "1e+06" || jsonField(t, rewritten, "parent_id") != "2112150655" || jsonField(t, rewritten, "name") != "see+plus" {
		t.Fatalf("string parent rewrite = %s", rewritten)
	}
	rewritten, changed, err = rewriteParentIDJSON("transactions", `{"id":1234567,"parent_id":"2.112150655e+09","account_id":"2.112150655e+09","external_id":"2.112150655e+09","name":"A & B"}`, subs)
	if err != nil || !changed {
		t.Fatalf("rewrite numeric parent: %v changed=%v", err, changed)
	}
	if jsonField(t, rewritten, "id") != "1234567" || jsonField(t, rewritten, "parent_id") != "2112150655" || jsonField(t, rewritten, "account_id") != "2112150655" || jsonField(t, rewritten, "external_id") != "2.112150655e+09" || jsonField(t, rewritten, "name") != "A & B" {
		t.Fatalf("numeric parent rewrite = %s", rewritten)
	}
	if strings.Contains(rewritten, `\u0026`) {
		t.Fatalf("rewritten JSON escaped &: %s", rewritten)
	}
	unchanged, changed, err := rewriteParentIDJSON("transactions", `not-json`, subs)
	if err != nil || changed || unchanged != `not-json` {
		t.Fatalf("invalid JSON rewrite = %q changed=%v err=%v", unchanged, changed, err)
	}

	if isInjectedParentIDKey("transactions", "id") || isInjectedParentIDKey("transactions", "bare_id") || isInjectedParentIDKey("transactions", "") || isInjectedParentIDKey("transactions", "name") {
		t.Fatal("identity or display keys were treated as parent ids")
	}
	if !isInjectedParentIDKey("transactions", "parent_id") || !isInjectedParentIDKey("transactions", "account_id") || !isInjectedParentIDKey("transactions", "accounts_id") {
		t.Fatal("injected parent keys were not recognized")
	}
	if isInjectedParentIDKey("transactions", "external_id") || isInjectedParentIDKey("accounts", "external_id") || isInjectedParentIDKey("widgets", "widget_id") {
		t.Fatal("native id fields were treated as injected parents")
	}

	if err := numericIDRowsAffected(fakeResult{n: 1}, "re-keying resource", "accounts", "1"); err != nil {
		t.Fatalf("one row: %v", err)
	}
	if err := numericIDRowsAffected(fakeResult{n: 0}, "re-keying resource", "accounts", "1"); err == nil || !strings.Contains(err.Error(), "changed 0 rows") {
		t.Fatalf("zero rows: %v", err)
	}
	if err := numericIDRowsAffected(fakeResult{err: errors.New("boom")}, "re-keying resource", "accounts", "1"); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("rows affected error: %v", err)
	}
}

type fakeResult struct {
	n   int64
	err error
}

func (f fakeResult) LastInsertId() (int64, error) { return 0, nil }
func (f fakeResult) RowsAffected() (int64, error) { return f.n, f.err }

func TestMigrateCanonicalNumericIDs(t *testing.T) {
	if StoreSchemaVersion != 9 {
		t.Fatalf("StoreSchemaVersion = %d, want 9 for the non-learn migration fixture", StoreSchemaVersion)
	}
	dbPath := filepath.Join(t.TempDir(), "data.db")
	s, err := Open(dbPath)
	if err != nil {
		t.Fatalf("create current store: %v", err)
	}

	refetched := json.RawMessage(`{"id":2112150655,"name":"refetchedacct","description":"refetched description","summary":"refetched summary"}`)
	if err := s.UpsertAccounts(refetched); err != nil {
		t.Fatalf("seed refetched account: %v", err)
	}
	winner := json.RawMessage(`{"id":1000001,"parent_id":"2112150655","account_id":"2112150655","name":"keptzxqtoken","description":"current description","summary":"current summary"}`)
	if err := s.UpsertTransactions(winner); err != nil {
		t.Fatalf("seed collision winner: %v", err)
	}

	rent := json.RawMessage(`{"id":1234567,"parent_id":"2.112150655e+09","account_id":"2.112150655e+09","external_id":"2.112150655e+09","name":"A & B","description":"rentzxqtoken","summary":"rent summary"}`)
	seedNumericID(t, s, "transactions", "1.234567e+06", rent, s.upsertTransactionsTx)
	stale := json.RawMessage(`{"id":1000001,"parent_id":"2.112150655e+09","account_id":"2.112150655e+09","name":"dropzxqtoken","description":"stale description","summary":"stale summary"}`)
	seedNumericID(t, s, "transactions", "1.000001e+06", stale, s.upsertTransactionsTx)
	txn9 := json.RawMessage(`{"id":"txn-9","parent_id":"2.112150655e+09","account_id":"2.112150655e+09","name":"compositeokx","description":"composite description","summary":"composite summary"}`)
	seedNumericID(t, s, "transactions", "txn-9\x002.112150655e+09", txn9, s.upsertTransactionsTx)
	refetchChild := json.RawMessage(`{"id":"txn-refetch","parent_id":"2.112150655e+09","account_id":"2.112150655e+09","name":"refetchtokenx","description":"refetch description","summary":"refetch summary"}`)
	seedNumericID(t, s, "transactions", "txn-refetch", refetchChild, s.upsertTransactionsTx)
	blocked := json.RawMessage(`{"id":"txn-blocked","parent_id":"1e+06","account_id":"1e+06","name":"blockedtokenx","description":"blocked description","summary":"blocked summary"}`)
	seedNumericID(t, s, "transactions", "txn-blocked", blocked, s.upsertTransactionsTx)
	conflictChild := json.RawMessage(`{"id":"txn-conflict","parent_id":"9.007199254740992e+15","account_id":"9.007199254740992e+15","name":"conflicttokenx","description":"conflict description","summary":"conflict summary"}`)
	seedNumericID(t, s, "transactions", "txn-conflict", conflictChild, s.upsertTransactionsTx)

	negative := json.RawMessage(`{"id":-1234567,"name":"negativex","description":"negative description","summary":"negative summary"}`)
	seedNumericID(t, s, "accounts", "-1.234567e+06", negative, s.upsertAccountsTx)
	fraction := json.RawMessage(`{"id":1234567.25,"name":"fractionx","description":"fraction description","summary":"fraction summary"}`)
	seedNumericID(t, s, "accounts", "1.23456725e+06", fraction, s.upsertAccountsTx)
	tiny := json.RawMessage(`{"id":0.000012345,"name":"tinyidx","description":"tiny description","summary":"tiny summary"}`)
	seedNumericID(t, s, "accounts", "1.2345e-05", tiny, s.upsertAccountsTx)
	snowOne := json.RawMessage(`{"id":9007199254740993,"name":"snowone","description":"snow one","summary":"snow one"}`)
	seedNumericID(t, s, "accounts", "9.007199254740992e+15", snowOne, s.upsertAccountsTx)
	snowTwo := json.RawMessage(`{"id":9007199254740992,"name":"snowtwo","description":"snow two","summary":"snow two"}`)
	seedNumericID(t, s, "widgets", "9.007199254740992e+15", snowTwo, s.upsertWidgetsTx)
	million := json.RawMessage(`{"id":1000000,"name":"millionx","description":"million description","summary":"million summary"}`)
	seedNumericID(t, s, "accounts", "1e+06", million, s.upsertAccountsTx)
	branch := json.RawMessage(`{"id":"1e+06","name":"branchnamex","description":"branch description","summary":"branch summary"}`)
	seedNumericID(t, s, "branches", "1e+06", branch, s.upsertBranchesTx)
	plain := json.RawMessage(`{"id":"plain-branch","name":"plainbranch","description":"see+plus","summary":"plain summary"}`)
	seedNumericID(t, s, "branches", "plain-branch", plain, s.upsertBranchesTx)

	const batchN = numericIDLegacyBatchSize + 1
	for i := 0; i < batchN; i++ {
		n := 2000000 + i
		payload := json.RawMessage(fmt.Sprintf(`{"id":%d,"name":"batchtokenx","description":"batch %d","summary":"batch"}`, n, n))
		seedNumericID(t, s, "accounts", fmt.Sprintf("%v", float64(n)), payload, s.upsertAccountsTx)
	}
	if _, err := s.DB().Exec(`INSERT INTO resources (id, resource_type, data) VALUES ('not-json-e+legacy', 'notes', 'not-json')`); err != nil {
		t.Fatalf("seed invalid JSON: %v", err)
	}
	if _, err := s.DB().Exec(`INSERT INTO resources (id, resource_type, data) VALUES ('9.99e+02', 'notes', '')`); err != nil {
		t.Fatalf("seed empty data: %v", err)
	}

	if _, err := s.DB().Exec(fmt.Sprintf("PRAGMA user_version = %d", StoreSchemaVersion-1)); err != nil {
		t.Fatalf("stamp pre-migration version: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("close seeded store: %v", err)
	}

	upgraded, err := Open(dbPath)
	if err != nil {
		t.Fatalf("open pre-migration store: %v", err)
	}
	db := upgraded.DB()
	requireNumericTable(t, db, "accounts")
	requireNumericTable(t, db, "transactions")
	requireNumericTable(t, db, "transactions_fts")
	requireNumericTable(t, db, "branches")
	requireNumericTable(t, db, "widgets")

	const parent = "2112150655"
	rentID := "1234567\x00" + parent
	refetchID := "txn-refetch\x00" + parent
	txn9ID := "txn-9\x00" + parent
	winnerID := "1000001\x00" + parent
	blockedID := "txn-blocked\x001e+06"
	conflictID := "txn-conflict\x009.007199254740992e+15"

	if got := mustResourceData(t, db, "accounts", parent); got != string(refetched) {
		t.Fatalf("refetched account changed: %s", got)
	}
	requireNumericCount(t, db, `SELECT COUNT(*) FROM resources WHERE resource_type = 'accounts' AND id = '2.112150655e+09'`, 0)
	if _, err := upgraded.Get("accounts", parent); err != nil {
		t.Fatalf("get refetched account: %v", err)
	}
	if _, err := upgraded.Get("accounts", "2.112150655e+09"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("get exponent account err = %v, want sql.ErrNoRows", err)
	}

	rentData := mustResourceData(t, db, "transactions", rentID)
	requireJSONField(t, rentData, "id", "1234567")
	requireJSONField(t, rentData, "parent_id", parent)
	requireJSONField(t, rentData, "account_id", parent)
	requireJSONField(t, rentData, "external_id", "2.112150655e+09")
	requireJSONField(t, rentData, "description", "rentzxqtoken")
	requireJSONField(t, rentData, "name", "A & B")
	if strings.Contains(rentData, `\u0026`) {
		t.Fatalf("rent JSON escaped &: %s", rentData)
	}
	requireNumericCount(t, db, `SELECT COUNT(*) FROM resources WHERE resource_type = 'transactions' AND (id = '1.234567e+06' OR id = '1.234567e+06' || char(0) || '2.112150655e+09')`, 0)
	if _, err := upgraded.Get("transactions", rentID); err != nil {
		t.Fatalf("get rent transaction: %v", err)
	}
	if _, err := upgraded.Get("transactions", "1.234567e+06"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("get legacy rent id err = %v, want sql.ErrNoRows", err)
	}

	refetchData := mustResourceData(t, db, "transactions", refetchID)
	requireJSONField(t, refetchData, "parent_id", parent)
	requireJSONField(t, refetchData, "id", "txn-refetch")
	txn9Data := mustResourceData(t, db, "transactions", txn9ID)
	requireJSONField(t, txn9Data, "parent_id", parent)

	if got := mustResourceData(t, db, "transactions", winnerID); got != string(winner) {
		t.Fatalf("collision winner = %s, want current payload", got)
	}
	requireNumericCount(t, db, `SELECT COUNT(*) FROM resources WHERE resource_type = 'transactions' AND id = ?`, 0, "1.000001e+06\x002.112150655e+09")
	requireNumericCount(t, db, `SELECT COUNT(*) FROM resources WHERE resource_type = 'transactions' AND instr(data, 'dropzxqtoken') > 0`, 0)
	if _, err := upgraded.Get("transactions", "1.000001e+06"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("get stale id err = %v, want sql.ErrNoRows", err)
	}

	if got := mustResourceData(t, db, "branches", "1e+06"); got != string(branch) {
		t.Fatalf("string branch id changed: %s", got)
	}
	if _, err := upgraded.Get("branches", "1e+06"); err != nil {
		t.Fatalf("get string branch: %v", err)
	}
	if got := mustResourceData(t, db, "branches", "plain-branch"); got != string(plain) {
		t.Fatalf("see+plus description changed: %s", got)
	}
	millionData := mustResourceData(t, db, "accounts", "1000000")
	requireJSONField(t, millionData, "id", "1000000")
	requireJSONField(t, millionData, "name", "millionx")
	requireNumericCount(t, db, `SELECT COUNT(*) FROM resources WHERE resource_type = 'accounts' AND id = '1e+06'`, 0)
	blockedData := mustResourceData(t, db, "transactions", blockedID)
	requireJSONField(t, blockedData, "parent_id", "1e+06")
	requireJSONField(t, blockedData, "account_id", "1e+06")

	snowData := mustResourceData(t, db, "accounts", "9007199254740993")
	requireJSONField(t, snowData, "id", "9007199254740993")
	snowTwoData := mustResourceData(t, db, "widgets", "9007199254740992")
	requireJSONField(t, snowTwoData, "id", "9007199254740992")
	requireNumericCount(t, db, `SELECT COUNT(*) FROM resources WHERE id = '9.007199254740992e+15'`, 0)
	conflictData := mustResourceData(t, db, "transactions", conflictID)
	requireJSONField(t, conflictData, "parent_id", "9.007199254740992e+15")

	requireJSONField(t, mustResourceData(t, db, "accounts", "-1234567"), "id", "-1234567")
	requireJSONField(t, mustResourceData(t, db, "accounts", "1234567.25"), "id", "1234567.25")
	requireJSONField(t, mustResourceData(t, db, "accounts", "0.000012345"), "id", "0.000012345")
	requireNumericCount(t, db, `SELECT COUNT(*) FROM resources WHERE id IN ('-1.234567e+06', '1.23456725e+06', '1.2345e-05')`, 0)

	if got := mustResourceData(t, db, "notes", "not-json-e+legacy"); got != "not-json" {
		t.Fatalf("invalid JSON changed: %s", got)
	}
	if got := mustResourceData(t, db, "notes", "9.99e+02"); got != "" {
		t.Fatalf("empty data changed: %q", got)
	}

	for i := 0; i < batchN; i++ {
		n := 2000000 + i
		dec := strconv.Itoa(n)
		legacyID := fmt.Sprintf("%v", float64(n))
		requireJSONField(t, mustResourceData(t, db, "accounts", dec), "id", dec)
		if legacyID != dec {
			requireNumericCount(t, db, `SELECT COUNT(*) FROM resources WHERE resource_type = 'accounts' AND id = ?`, 0, legacyID)
		}
	}

	var parentCol, accountCol, bare string
	if err := db.QueryRow(`SELECT parent_id, account_id, bare_id FROM transactions WHERE id = ?`, rentID).Scan(&parentCol, &accountCol, &bare); err != nil {
		t.Fatalf("read typed rent row: %v", err)
	}
	if parentCol != parent || accountCol != parent || bare != "1234567" {
		t.Fatalf("typed rent = parent %q account %q bare %q", parentCol, accountCol, bare)
	}
	var externalCol string
	if err := db.QueryRow(`SELECT external_id FROM transactions WHERE id = ?`, rentID).Scan(&externalCol); err != nil {
		t.Fatalf("read typed external id: %v", err)
	}
	if externalCol != "2.112150655e+09" {
		t.Fatalf("typed external_id = %q", externalCol)
	}
	if err := db.QueryRow(`SELECT parent_id, account_id FROM transactions WHERE id = ?`, blockedID).Scan(&parentCol, &accountCol); err != nil {
		t.Fatalf("read typed blocked row: %v", err)
	}
	if parentCol != "1e+06" || accountCol != "1e+06" {
		t.Fatalf("typed blocked parent ids = %q %q", parentCol, accountCol)
	}
	var typedWinner string
	if err := db.QueryRow(`SELECT data FROM transactions WHERE id = ?`, winnerID).Scan(&typedWinner); err != nil {
		t.Fatalf("read typed winner: %v", err)
	}
	if typedWinner != string(winner) {
		t.Fatalf("typed winner = %s", typedWinner)
	}
	requireNumericCount(t, db, `SELECT COUNT(*) FROM transactions WHERE id = ?`, 0, "1.000001e+06")
	requireNumericCount(t, db, `SELECT COUNT(*) FROM accounts WHERE id = '1000000'`, 1)
	requireNumericCount(t, db, `SELECT COUNT(*) FROM accounts WHERE id = '1e+06'`, 0)
	requireNumericCount(t, db, `SELECT COUNT(*) FROM branches WHERE id = '1e+06'`, 1)

	requireNumericCount(t, db, `SELECT COUNT(*) FROM resources WHERE resource_type = 'transactions'`, 6)
	requireNumericCount(t, db, `SELECT COUNT(*) FROM transactions`, 6)
	requireNumericCount(t, db, `SELECT COUNT(*) FROM resources_fts WHERE resources_fts MATCH ?`, 1, FTSMatchQuery("rentzxqtoken"))
	requireNumericCount(t, db, `SELECT COUNT(*) FROM resources_fts WHERE resources_fts MATCH ?`, 1, FTSMatchQuery("keptzxqtoken"))
	requireNumericCount(t, db, `SELECT COUNT(*) FROM resources_fts WHERE resources_fts MATCH ?`, 0, FTSMatchQuery("dropzxqtoken"))
	requireNumericCount(t, db, `SELECT COUNT(*) FROM resources_fts WHERE rowid = ? AND id = ?`, 1, ftsRowID("transactions", rentID), rentID)
	requireNumericCount(t, db, `SELECT COUNT(*) FROM resources_fts WHERE rowid = ?`, 0, ftsRowID("transactions", "1.234567e+06"))
	requireNumericCount(t, db, `SELECT COUNT(*) FROM transactions_fts`, 6)
	requireNumericCount(t, db, `SELECT COUNT(*) FROM transactions_fts WHERE rowid NOT IN (SELECT rowid FROM transactions)`, 0)
	requireNumericCount(t, db, `SELECT COUNT(*) FROM transactions_fts WHERE transactions_fts MATCH ?`, 1, FTSMatchQuery("rentzxqtoken"))
	requireNumericCount(t, db, `SELECT COUNT(*) FROM transactions_fts WHERE transactions_fts MATCH ?`, 0, FTSMatchQuery("dropzxqtoken"))
	requireNumericSearch(t, upgraded, "rentzxqtoken", 1)
	requireNumericSearch(t, upgraded, "keptzxqtoken", 1)
	requireNumericSearch(t, upgraded, "dropzxqtoken", 0)
	requireNumericSearch(t, upgraded, "branchnamex", 1)
	var resourceCount, ftsCount int
	if err := db.QueryRow(`SELECT COUNT(*) FROM resources`).Scan(&resourceCount); err != nil {
		t.Fatalf("count resources: %v", err)
	}
	if err := db.QueryRow(`SELECT COUNT(*) FROM resources_fts`).Scan(&ftsCount); err != nil {
		t.Fatalf("count resources_fts: %v", err)
	}
	if resourceCount != ftsCount {
		t.Fatalf("resources_fts rows = %d, resources = %d", ftsCount, resourceCount)
	}
	requireNumericCount(t, db, `SELECT COUNT(*) FROM resources_fts WHERE resources_fts MATCH ?`, batchN, FTSMatchQuery("batchtokenx"))

	if version, err := upgraded.SchemaVersion(); err != nil || version != StoreSchemaVersion {
		t.Fatalf("upgraded version = %d, %v", version, err)
	}
	snapshot := resourceSnapshot(t, db)
	typedSnap := typedTransactionSnapshot(t, db)
	if err := upgraded.Close(); err != nil {
		t.Fatalf("close upgraded store: %v", err)
	}

	reopened, err := Open(dbPath)
	if err != nil {
		t.Fatalf("reopen current store: %v", err)
	}
	if got := resourceSnapshot(t, reopened.DB()); got != snapshot {
		t.Fatalf("second open changed rows")
	}
	if got := typedTransactionSnapshot(t, reopened.DB()); got != typedSnap {
		t.Fatalf("second open changed typed rows")
	}
	if _, err := reopened.DB().Exec(`INSERT INTO resources (id, resource_type, data) VALUES ('note-sentinel', 'notes', '{"name":"ordinary"}')`); err != nil {
		t.Fatalf("seed sentinel resource: %v", err)
	}
	if _, err := reopened.DB().Exec(`DELETE FROM resources_fts WHERE rowid = ?`, ftsRowID("notes", "note-sentinel")); err != nil {
		t.Fatalf("clear sentinel fts: %v", err)
	}
	if _, err := reopened.DB().Exec(`INSERT INTO resources_fts (rowid, id, resource_type, content) VALUES (?, 'note-sentinel', 'notes', 'sentinel-after-migration')`, ftsRowID("notes", "note-sentinel")); err != nil {
		t.Fatalf("seed sentinel fts: %v", err)
	}
	if _, err := reopened.DB().Exec(fmt.Sprintf("PRAGMA user_version = %d", StoreSchemaVersion-1)); err != nil {
		t.Fatalf("downgrade for second pass: %v", err)
	}
	if err := reopened.Close(); err != nil {
		t.Fatalf("close before second pass: %v", err)
	}

	again, err := Open(dbPath)
	if err != nil {
		t.Fatalf("second migration pass: %v", err)
	}
	defer again.Close()
	if got := resourceSnapshot(t, again.DB()); !snapshotUnchanged(snapshot, got) {
		t.Fatalf("second pass changed migrated rows")
	}
	if got := typedTransactionSnapshot(t, again.DB()); got != typedSnap {
		t.Fatalf("second pass changed typed rows")
	}
	var sentinel string
	if err := again.DB().QueryRow(`SELECT content FROM resources_fts WHERE resource_type = 'notes' AND id = 'note-sentinel'`).Scan(&sentinel); err != nil {
		t.Fatalf("read sentinel after second pass: %v", err)
	}
	if sentinel != "sentinel-after-migration" {
		t.Fatalf("second pass rebuilt FTS, sentinel = %q", sentinel)
	}
}

func TestNumericIDNoLegacyRowsUnchanged(t *testing.T) {
	if StoreSchemaVersion != 9 {
		t.Fatalf("StoreSchemaVersion = %d, want 9", StoreSchemaVersion)
	}
	dbPath := filepath.Join(t.TempDir(), "data.db")
	s, err := Open(dbPath)
	if err != nil {
		t.Fatalf("create store: %v", err)
	}
	payload := json.RawMessage(`{"id":"user-1","name":"alice","description":"plain","summary":"plain"}`)
	if err := s.UpsertAccounts(payload); err != nil {
		t.Fatalf("seed account: %v", err)
	}
	if _, err := s.DB().Exec(`DELETE FROM resources_fts WHERE rowid = ?`, ftsRowID("accounts", "user-1")); err != nil {
		t.Fatalf("clear fts: %v", err)
	}
	if _, err := s.DB().Exec(`INSERT INTO resources_fts (rowid, id, resource_type, content) VALUES (?, 'user-1', 'accounts', 'sentinel-plain')`, ftsRowID("accounts", "user-1")); err != nil {
		t.Fatalf("seed sentinel fts: %v", err)
	}
	before := mustResourceData(t, s.DB(), "accounts", "user-1")
	if _, err := s.DB().Exec(fmt.Sprintf("PRAGMA user_version = %d", StoreSchemaVersion-1)); err != nil {
		t.Fatalf("downgrade: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	opened, err := Open(dbPath)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer opened.Close()
	if got := mustResourceData(t, opened.DB(), "accounts", "user-1"); got != before {
		t.Fatalf("plain row changed: %s", got)
	}
	var content string
	if err := opened.DB().QueryRow(`SELECT content FROM resources_fts WHERE resource_type = 'accounts' AND id = 'user-1'`).Scan(&content); err != nil {
		t.Fatalf("read sentinel: %v", err)
	}
	if content != "sentinel-plain" {
		t.Fatalf("no-legacy open rebuilt FTS, content = %q", content)
	}
	if version, err := opened.SchemaVersion(); err != nil || version != StoreSchemaVersion {
		t.Fatalf("version = %d, %v", version, err)
	}
}

func TestNumericIDStringIDKeepsFTS(t *testing.T) {
	if StoreSchemaVersion != 9 {
		t.Fatalf("StoreSchemaVersion = %d, want 9", StoreSchemaVersion)
	}
	dbPath := filepath.Join(t.TempDir(), "data.db")
	s, err := Open(dbPath)
	if err != nil {
		t.Fatalf("create store: %v", err)
	}
	branch := json.RawMessage(`{"id":"1e+06","name":"branchnamex","description":"see+plus","summary":"branch summary"}`)
	seedNumericID(t, s, "branches", "1e+06", branch, s.upsertBranchesTx)
	plain := json.RawMessage(`{"id":"user-1","name":"alice","description":"plain","summary":"plain"}`)
	if err := s.UpsertAccounts(plain); err != nil {
		t.Fatalf("seed account: %v", err)
	}
	if _, err := s.DB().Exec(`DELETE FROM resources_fts WHERE rowid = ?`, ftsRowID("accounts", "user-1")); err != nil {
		t.Fatalf("clear fts: %v", err)
	}
	if _, err := s.DB().Exec(`INSERT INTO resources_fts (rowid, id, resource_type, content) VALUES (?, 'user-1', 'accounts', 'sentinel-string-id')`, ftsRowID("accounts", "user-1")); err != nil {
		t.Fatalf("seed sentinel fts: %v", err)
	}
	if _, err := s.DB().Exec(fmt.Sprintf("PRAGMA user_version = %d", StoreSchemaVersion-1)); err != nil {
		t.Fatalf("downgrade: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	opened, err := Open(dbPath)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer opened.Close()
	if got := mustResourceData(t, opened.DB(), "branches", "1e+06"); got != string(branch) {
		t.Fatalf("string id changed: %s", got)
	}
	var content string
	if err := opened.DB().QueryRow(`SELECT content FROM resources_fts WHERE resource_type = 'accounts' AND id = 'user-1'`).Scan(&content); err != nil {
		t.Fatalf("read sentinel: %v", err)
	}
	if content != "sentinel-string-id" {
		t.Fatalf("string-id open rebuilt FTS, content = %q", content)
	}
}

func seedNumericID(t *testing.T, s *Store, resource, id string, data json.RawMessage, upsert func(*sql.Tx, string, map[string]any, json.RawMessage) error) {
	t.Helper()
	obj, err := DecodeJSONObject(data)
	if err != nil {
		t.Fatalf("decode %s/%q: %v", resource, id, err)
	}
	tx, err := s.DB().Begin()
	if err != nil {
		t.Fatalf("begin %s/%q: %v", resource, id, err)
	}
	defer tx.Rollback()
	if err := s.upsertGenericResourceTx(tx, resource, id, data); err != nil {
		t.Fatalf("seed generic %s/%q: %v", resource, id, err)
	}
	if upsert != nil {
		if err := upsert(tx, id, obj, data); err != nil {
			t.Fatalf("seed typed %s/%q: %v", resource, id, err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit %s/%q: %v", resource, id, err)
	}
}

func requireNumericTable(t *testing.T, db *sql.DB, name string) {
	t.Helper()
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE name = ?`, name).Scan(&n); err != nil || n != 1 {
		var names []string
		rows, err := db.Query(`SELECT name FROM sqlite_master WHERE type IN ('table', 'view') ORDER BY name`)
		if err == nil {
			defer rows.Close()
			for rows.Next() {
				var one string
				if err := rows.Scan(&one); err == nil {
					names = append(names, one)
				}
			}
		}
		t.Fatalf("missing %s (have %s): %v", name, strings.Join(names, ","), err)
	}
}

func requireNumericCount(t *testing.T, db *sql.DB, query string, want int, args ...any) {
	t.Helper()
	var got int
	if err := db.QueryRow(query, args...).Scan(&got); err != nil {
		dumpNumericResources(t, db)
		t.Fatalf("count %s: %v", query, err)
	}
	if got != want {
		dumpNumericResources(t, db)
		t.Fatalf("count %s = %d, want %d (%v)", query, got, want, args)
	}
}

func mustResourceData(t *testing.T, db *sql.DB, resource, id string) string {
	t.Helper()
	var got string
	if err := db.QueryRow(`SELECT data FROM resources WHERE resource_type = ? AND id = ?`, resource, id).Scan(&got); err != nil {
		dumpNumericResources(t, db)
		t.Fatalf("read %s/%q: %v", resource, id, err)
	}
	return got
}

func requireJSONField(t *testing.T, raw, key, want string) {
	t.Helper()
	if got := jsonField(t, raw, key); got != want {
		t.Fatalf("%s = %q, want %q in %s", key, got, want, raw)
	}
}

func jsonField(t *testing.T, raw, key string) string {
	t.Helper()
	var obj map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &obj); err != nil {
		t.Fatalf("unmarshal %s: %v (%s)", key, err, raw)
	}
	value, ok := obj[key]
	if !ok {
		t.Fatalf("missing %s in %s", key, raw)
	}
	if len(value) > 0 && value[0] == '"' {
		var s string
		if err := json.Unmarshal(value, &s); err != nil {
			t.Fatalf("string %s: %v", key, err)
		}
		return s
	}
	return string(value)
}

func requireNumericSearch(t *testing.T, s *Store, token string, want int) {
	t.Helper()
	hits, err := s.Search(token, 10)
	if err != nil {
		t.Fatalf("search %s: %v", token, err)
	}
	if len(hits) != want {
		t.Fatalf("search %s hits = %d, want %d (%s)", token, len(hits), want, hits)
	}
}

func resourceSnapshot(t *testing.T, db *sql.DB) string {
	t.Helper()
	rows, err := db.Query(`SELECT resource_type, id, data FROM resources ORDER BY resource_type, id`)
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	defer rows.Close()
	var b strings.Builder
	for rows.Next() {
		var resource, id, data string
		if err := rows.Scan(&resource, &id, &data); err != nil {
			t.Fatalf("snapshot scan: %v", err)
		}
		fmt.Fprintf(&b, "%s\t%q\t%s\n", resource, id, data)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("snapshot rows: %v", err)
	}
	return b.String()
}

func typedTransactionSnapshot(t *testing.T, db *sql.DB) string {
	t.Helper()
	rows, err := db.Query(`SELECT id, parent_id, account_id, data FROM transactions ORDER BY id`)
	if err != nil {
		t.Fatalf("typed snapshot: %v", err)
	}
	defer rows.Close()
	var b strings.Builder
	for rows.Next() {
		var id, parentID, accountID, data string
		if err := rows.Scan(&id, &parentID, &accountID, &data); err != nil {
			t.Fatalf("typed snapshot scan: %v", err)
		}
		fmt.Fprintf(&b, "%q\t%s\t%s\t%s\n", id, parentID, accountID, data)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("typed snapshot rows: %v", err)
	}
	return b.String()
}

func snapshotUnchanged(before, after string) bool {
	for _, line := range strings.Split(strings.TrimSuffix(before, "\n"), "\n") {
		if line == "" {
			continue
		}
		if !strings.Contains(after, line+"\n") && !strings.HasSuffix(after, line) {
			return false
		}
	}
	return true
}

func dumpNumericResources(t *testing.T, db *sql.DB) {
	t.Helper()
	rows, err := db.Query(`SELECT resource_type, replace(id, char(0), '|'), data FROM resources ORDER BY 1, 2`)
	if err != nil {
		t.Logf("dump: %v", err)
		return
	}
	defer rows.Close()
	for rows.Next() {
		var resource, id, data string
		if err := rows.Scan(&resource, &id, &data); err == nil {
			t.Logf("row %s %s %s", resource, id, data)
		}
	}
}
