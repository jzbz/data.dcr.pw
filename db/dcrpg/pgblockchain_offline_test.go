package dcrpg

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/decred/dcrd/chaincfg/chainhash"
	"github.com/decred/dcrd/chaincfg/v3"
	"github.com/decred/dcrd/dcrutil/v4"
	"github.com/decred/dcrd/wire"
	"github.com/decred/dcrdata/db/dcrpg/v8/internal"
	"github.com/decred/dcrdata/v8/db/cache"
	"github.com/decred/dcrdata/v8/db/dbtypes"
	"github.com/decred/dcrdata/v8/txhelpers"
)

func TestIsRetryError(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{"true", retryError{}, true},
		{"false", errors.New("adsf"), false},
		{"nil false", nil, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := IsRetryError(tt.err); got != tt.want {
				t.Errorf("IsRetryError() = %v, want %v", got, tt.want)
			}
		})
	}
}

type countingTxGetter struct {
	calls map[chainhash.Hash]int
	fail  bool
}

func (g *countingTxGetter) GetRawTransaction(_ context.Context, txHash *chainhash.Hash) (*dcrutil.Tx, error) {
	g.calls[*txHash]++
	if g.fail {
		return nil, errors.New("no such tx")
	}
	msgTx := wire.NewMsgTx()
	msgTx.LockTime = uint32(txHash[0])
	return dcrutil.NewTx(msgTx), nil
}

func TestRawTxMemo(t *testing.T) {
	ctx := context.Background()
	h1, h2 := chainhash.Hash{1}, chainhash.Hash{2}

	g := &countingTxGetter{calls: make(map[chainhash.Hash]int)}
	m := &rawTxMemo{c: g}
	for _, h := range []chainhash.Hash{h1, h2, h1, h1, h2} {
		tx, err := m.GetRawTransaction(ctx, &h)
		if err != nil {
			t.Fatalf("GetRawTransaction(%v): %v", h, err)
		}
		if tx.MsgTx().LockTime != uint32(h[0]) {
			t.Fatalf("GetRawTransaction(%v) returned the wrong transaction", h)
		}
	}
	if g.calls[h1] != 1 || g.calls[h2] != 1 {
		t.Errorf("expected one lookup per hash, got %d and %d", g.calls[h1], g.calls[h2])
	}

	// Failures are not remembered.
	g = &countingTxGetter{calls: make(map[chainhash.Hash]int), fail: true}
	m = &rawTxMemo{c: g}
	for range 2 {
		if _, err := m.GetRawTransaction(ctx, &h1); err == nil {
			t.Fatal("expected an error")
		}
	}
	if g.calls[h1] != 2 {
		t.Errorf("expected failed lookups to be retried, got %d calls", g.calls[h1])
	}
}

type stubConnector struct {
	queryFn   func(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error)
	execFn    func(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error)
	prepareFn func(query string) (driver.Stmt, error)
	beginFn   func() (driver.Tx, error)
}

func (c *stubConnector) Connect(context.Context) (driver.Conn, error) {
	return &stubConn{queryFn: c.queryFn, execFn: c.execFn, prepareFn: c.prepareFn, beginFn: c.beginFn}, nil
}
func (c *stubConnector) Driver() driver.Driver { return nil }

type stubConn struct {
	queryFn   func(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error)
	execFn    func(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error)
	prepareFn func(query string) (driver.Stmt, error)
	beginFn   func() (driver.Tx, error)
}

func (c *stubConn) Prepare(query string) (driver.Stmt, error) {
	if c.prepareFn != nil {
		return c.prepareFn(query)
	}
	return nil, errors.New("unimplemented")
}
func (c *stubConn) Close() error { return nil }
func (c *stubConn) Begin() (driver.Tx, error) {
	if c.beginFn != nil {
		return c.beginFn()
	}
	return nil, errors.New("unimplemented")
}
func (c *stubConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	return c.queryFn(ctx, query, args)
}
func (c *stubConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	if c.execFn != nil {
		return c.execFn(ctx, query, args)
	}
	return nil, errors.New("unimplemented")
}

type stubStmt struct{}

func (s *stubStmt) Close() error  { return nil }
func (s *stubStmt) NumInput() int { return -1 }
func (s *stubStmt) Exec([]driver.Value) (driver.Result, error) {
	return nil, errors.New("unimplemented")
}
func (s *stubStmt) Query([]driver.Value) (driver.Rows, error) {
	return nil, errors.New("unimplemented")
}

type stubTx struct {
	committed  bool
	rolledBack bool
}

func (t *stubTx) Commit() error   { t.committed = true; return nil }
func (t *stubTx) Rollback() error { t.rolledBack = true; return nil }

type stubRows struct {
	cols []string
	data [][]driver.Value
	idx  int
}

func (r *stubRows) Columns() []string { return r.cols }
func (r *stubRows) Close() error      { return nil }
func (r *stubRows) Next(dest []driver.Value) error {
	if r.idx >= len(r.data) {
		return io.EOF
	}
	copy(dest, r.data[r.idx])
	r.idx++
	return nil
}

func TestAddressBalanceSkipsStaleCacheStoreOnTipChange(t *testing.T) {
	const testAddr = "DsUZxxoHJSty8DCfwfartwTYbuhmVct7tJu"
	h1 := dbtypes.ChainHash{1}
	h2 := dbtypes.ChainHash{2}

	var pgb *ChainDB
	db := sql.OpenDB(&stubConnector{
		queryFn: func(_ context.Context, _ string, _ []driver.NamedValue) (driver.Rows, error) {
			// Simulate a new block landing and clearing AddressCache while the
			// SQL query for tip h1 is still in flight.
			pgb.bestBlock.mtx.Lock()
			pgb.bestBlock.hash = h2
			pgb.bestBlock.height = 101
			pgb.bestBlock.mtx.Unlock()
			pgb.AddressCache.Clear([]string{testAddr})
			return &stubRows{
				cols: []string{"is_regular", "count", "total", "is_funding", "no_matching"},
				data: [][]driver.Value{{true, int64(1), int64(5000), true, true}},
			}, nil
		},
	})
	defer db.Close()

	pgb = &ChainDB{
		db:           db,
		chainParams:  chaincfg.MainNetParams(),
		queryTimeout: 5 * time.Second,
		bestBlock:    &BestBlock{hash: h1, height: 100},
		AddressCache: cache.NewAddressCache(1000, 100, 10000),
		CacheLocks: cacheLocks{
			bal:        cache.NewCacheLock(),
			rows:       cache.NewCacheLock(),
			rowsMerged: cache.NewCacheLock(),
			utxo:       cache.NewCacheLock(),
		},
	}

	bal, cacheUpdated, err := pgb.AddressBalance(context.Background(), testAddr)
	if err != nil {
		t.Fatalf("AddressBalance returned error: %v", err)
	}
	if bal == nil || bal.TotalUnspent != 5000 {
		t.Fatalf("unexpected balance returned to caller: %+v", bal)
	}
	if cacheUpdated {
		t.Fatalf("expected cacheUpdated=false when best block advanced during query, got true")
	}
	if cached, _ := pgb.AddressCache.Balance(testAddr); cached != nil {
		t.Fatalf("AddressCache was poisoned with stale balance %+v after tip advanced", cached)
	}

	// Verify caching still succeeds when the tip remains unchanged during query.
	sameTipDB := sql.OpenDB(&stubConnector{
		queryFn: func(_ context.Context, _ string, _ []driver.NamedValue) (driver.Rows, error) {
			return &stubRows{
				cols: []string{"is_regular", "count", "total", "is_funding", "no_matching"},
				data: [][]driver.Value{{true, int64(1), int64(9000), true, true}},
			}, nil
		},
	})
	defer sameTipDB.Close()
	pgb.db = sameTipDB

	bal, cacheUpdated, err = pgb.AddressBalance(context.Background(), testAddr)
	if err != nil {
		t.Fatalf("AddressBalance (same tip) returned error: %v", err)
	}
	if !cacheUpdated {
		t.Fatalf("expected cacheUpdated=true when tip did not change")
	}
	if cached, _ := pgb.AddressCache.Balance(testAddr); cached == nil || cached.TotalUnspent != 9000 {
		t.Fatalf("expected cached balance 9000, got %+v", cached)
	}
	if bal.TotalUnspent != 9000 {
		t.Fatalf("expected returned balance 9000, got %+v", bal)
	}
}

func TestStoreTxnsRollsBackOnInsertTxnsError(t *testing.T) {
	tx := &stubTx{}
	prepares := 0
	db := sql.OpenDB(&stubConnector{
		beginFn: func() (driver.Tx, error) {
			return tx, nil
		},
		prepareFn: func(_ string) (driver.Stmt, error) {
			prepares++
			if prepares <= 2 {
				return &stubStmt{}, nil
			}
			return nil, errors.New("simulated insertTxnsDbTxn prepare failure")
		},
	})
	defer db.Close()

	pgb := &ChainDB{db: db}
	_, _, _, _, _, err := pgb.storeTxns(nil, nil, nil, false)
	if err == nil {
		t.Fatal("expected error from storeTxns when insertTxnsDbTxn fails")
	}
	if !tx.rolledBack {
		t.Fatal("expected dbTx.Rollback() to be called when insertTxnsDbTxn fails, but transaction was leaked open")
	}
}

type stubMempoolChecker struct {
	outpoints *txhelpers.AddressOutpoints
	num       int64
}

func (s *stubMempoolChecker) UnconfirmedTxnsForAddress(string) (*txhelpers.AddressOutpoints, int64, error) {
	return s.outpoints, s.num, nil
}

func TestAddressDataInvalidAddressAndMissingPrevout(t *testing.T) {
	pgb := &ChainDB{chainParams: chaincfg.MainNetParams()}
	_, err := pgb.AddressData(context.Background(), "not-a-valid-address", 10, 0, dbtypes.AddrTxnAll)
	if !errors.Is(err, txhelpers.AddressErrorDecodeFailed) {
		t.Fatalf("expected txhelpers.AddressErrorDecodeFailed, got %v", err)
	}

	// Valid address with cached empty rows/balance and a mempool spend whose
	// prevout transaction is absent from TxnsStore must not panic.
	const testAddr = "DsUZxxoHJSty8DCfwfartwTYbuhmVct7tJu"
	h1 := dbtypes.ChainHash{1}
	addrCache := cache.NewAddressCache(1000, 100, 10000)
	blockID := cache.NewBlockID((*chainhash.Hash)(&h1), 100)
	addrCache.StoreRows(testAddr, []*dbtypes.AddressRow{}, blockID)
	addrCache.StoreBalance(testAddr, &dbtypes.AddressBalance{Address: testAddr}, blockID)

	spendTx := wire.NewMsgTx()
	spendTx.AddTxIn(wire.NewTxIn(&wire.OutPoint{Hash: chainhash.Hash{9}, Index: 0}, 0, nil))
	spendHash := spendTx.TxHash()

	pgb = &ChainDB{
		chainParams:  chaincfg.MainNetParams(),
		bestBlock:    &BestBlock{hash: h1, height: 100},
		AddressCache: addrCache,
		mp: &stubMempoolChecker{
			outpoints: &txhelpers.AddressOutpoints{
				Address: testAddr,
				PrevOuts: []txhelpers.PrevOut{{
					TxSpending: spendHash,
					InputIndex: 0,
				}},
				TxnsStore: map[chainhash.Hash]*txhelpers.TxWithBlockData{
					spendHash: {Tx: spendTx},
				},
			},
			num: 1,
		},
	}

	info, err := pgb.AddressData(context.Background(), testAddr, 10, 0, dbtypes.AddrTxnAll)
	if err != nil {
		t.Fatalf("AddressData with missing prevout returned unexpected error: %v", err)
	}
	if info == nil {
		t.Fatal("expected non-nil AddressInfo")
	}
}

func TestAnonymitySetEmptyAndAheadNoUnderflow(t *testing.T) {
	pgb := &ChainDB{
		mixSetDiffs: make(map[uint32]int64),
	}

	// Empty Blocks.Height must return immediately without uint32 underflow.
	emptyCharts := cache.NewChartData(context.Background(), 0, chaincfg.MainNetParams())
	rows, cancel, err := pgb.anonymitySet(context.Background(), emptyCharts)
	if err != nil {
		t.Fatalf("anonymitySet(empty) returned error: %v", err)
	}
	if rows != nil {
		rowsErr := rows.Err()
		_ = rows.Close()
		t.Fatalf("anonymitySet(empty) expected nil rows, got %v (err=%v)", rows, rowsErr)
	}
	cancel()
	if err := pgb.appendAnonymitySet(emptyCharts, nil); err != nil {
		t.Fatalf("appendAnonymitySet(empty) returned error: %v", err)
	}

	// AnonymitySet already longer than Blocks.Height must not underflow
	// targetDataHeight - nextDataHeight + 1 into a huge slice allocation.
	aheadCharts := cache.NewChartData(context.Background(), 0, chaincfg.MainNetParams())
	aheadCharts.Blocks.Height = []uint64{0, 1}
	aheadCharts.Blocks.AnonymitySet = []uint64{10, 20, 30, 40}
	rows, cancel, err = pgb.anonymitySet(context.Background(), aheadCharts)
	if err != nil {
		t.Fatalf("anonymitySet(ahead) returned error: %v", err)
	}
	if rows != nil {
		rowsErr := rows.Err()
		_ = rows.Close()
		t.Fatalf("anonymitySet(ahead) expected nil rows, got %v (err=%v)", rows, rowsErr)
	}
	cancel()
	if err := pgb.appendAnonymitySet(aheadCharts, nil); err != nil {
		t.Fatalf("appendAnonymitySet(ahead) returned error: %v", err)
	}
}

func TestSetTicketsPreservesSQLErrorOnRollback(t *testing.T) {
	txPool := &stubTx{}
	dbPool := sql.OpenDB(&stubConnector{
		beginFn:   func() (driver.Tx, error) { return txPool, nil },
		prepareFn: func(string) (driver.Stmt, error) { return &stubStmt{}, nil },
	})
	defer dbPool.Close()

	err := setPoolStatusForTickets(dbPool, []uint64{1}, []dbtypes.TicketPoolStatus{dbtypes.PoolStatusVoted})
	if err == nil {
		t.Fatal("setPoolStatusForTickets swallowed SQL exec error after successful rollback")
	}
	if !txPool.rolledBack {
		t.Fatal("setPoolStatusForTickets did not roll back transaction")
	}

	txSpend := &stubTx{}
	dbSpend := sql.OpenDB(&stubConnector{
		beginFn:   func() (driver.Tx, error) { return txSpend, nil },
		prepareFn: func(string) (driver.Stmt, error) { return &stubStmt{}, nil },
	})
	defer dbSpend.Close()

	err = setSpendingForTickets(dbSpend, []uint64{1}, []uint64{2}, []int64{10},
		[]dbtypes.TicketSpendType{dbtypes.TicketVoted}, []dbtypes.TicketPoolStatus{dbtypes.PoolStatusVoted})
	if err == nil {
		t.Fatal("setSpendingForTickets swallowed SQL exec error after successful rollback")
	}
	if !txSpend.rolledBack {
		t.Fatal("setSpendingForTickets did not roll back transaction")
	}
}

func TestRetrieveBlockSummaryRangeSteppedGuardsStepAndAlloc(t *testing.T) {
	// step <= 0 must return an error instead of panicking with divide-by-zero.
	for _, step := range []int64{0, -1} {
		if _, err := retrieveBlockSummaryRangeStepped(context.Background(), nil, 0, 10, step); err == nil {
			t.Fatalf("retrieveBlockSummaryRangeStepped(step=%d) expected error, got nil", step)
		}
	}

	// Wide range with large step should pre-allocate based on (high-low)/step+1,
	// not high-low+1.
	db := sql.OpenDB(&stubConnector{
		queryFn: func(_ context.Context, _ string, _ []driver.NamedValue) (driver.Rows, error) {
			return &stubRows{cols: []string{}}, nil
		},
	})
	defer db.Close()

	blocks, err := retrieveBlockSummaryRangeStepped(context.Background(), db, 0, 1_000_000, 1000)
	if err != nil {
		t.Fatalf("retrieveBlockSummaryRangeStepped returned error: %v", err)
	}
	if cap(blocks) > 2000 {
		t.Fatalf("over-allocated slice cap=%d for range 0..1000000 step 1000, want <= 2000", cap(blocks))
	}
}

type closeTrackingRows struct {
	stubRows
	closed bool
}

func (r *closeTrackingRows) Close() error {
	r.closed = true
	return nil
}

func TestAddressListScanAndAppendAnonymitySetClosesRows(t *testing.T) {
	var al addressList
	if err := al.Scan("{DsAddr1,DsAddr2}"); err != nil {
		t.Fatalf("addressList.Scan failed: %v", err)
	}
	if len(al) != 2 || al[0] != "DsAddr1" || al[1] != "DsAddr2" {
		t.Fatalf("addressList.Scan({DsAddr1,DsAddr2}) = %q, want [DsAddr1 DsAddr2]", []string(al))
	}
	if err := al.Scan("{DsSingle}"); err != nil {
		t.Fatalf("addressList.Scan single failed: %v", err)
	}
	if len(al) != 1 || al[0] != "DsSingle" {
		t.Fatalf("addressList.Scan({DsSingle}) = %q, want [DsSingle]", []string(al))
	}

	// Verify appendAnonymitySet closes rows even when rows.Scan returns an error.
	tracked := &closeTrackingRows{
		stubRows: stubRows{
			cols: []string{"value", "fund_height", "spend_height", "tree"},
			data: [][]driver.Value{{"not-an-int64", int64(0), nil, int64(0)}},
		},
	}
	db := sql.OpenDB(&stubConnector{
		queryFn: func(_ context.Context, _ string, _ []driver.NamedValue) (driver.Rows, error) {
			return tracked, nil
		},
	})
	defer db.Close()

	rows, err := db.QueryContext(context.Background(), "SELECT 1")
	if err != nil {
		t.Fatalf("QueryContext: %v", err)
	}
	charts := cache.NewChartData(context.Background(), 0, chaincfg.MainNetParams())
	charts.Blocks.Height = []uint64{0}
	if err := appendAnonymitySet(charts, rows); err == nil {
		t.Fatal("expected scan error from appendAnonymitySet")
	}
	if !tracked.closed {
		t.Fatal("appendAnonymitySet leaked *sql.Rows on scan error without closing it")
	}
}

func TestSelectAddressUnspentWithTxnFiltersMainchain(t *testing.T) {
	q := strings.ToLower(internal.SelectAddressUnspentWithTxn)
	if !strings.Contains(q, "transactions.is_mainchain") {
		t.Fatalf("SelectAddressUnspentWithTxn missing transactions.is_mainchain filter:\n%s",
			internal.SelectAddressUnspentWithTxn)
	}
	if !strings.Contains(q, "transactions.is_valid") {
		t.Fatalf("SelectAddressUnspentWithTxn missing transactions.is_valid filter:\n%s",
			internal.SelectAddressUnspentWithTxn)
	}
}

func TestBlockAndTreasuryQueriesFilterMainchain(t *testing.T) {
	queries := map[string]string{
		"SelectBlocksTicketsPrice":       internal.SelectBlocksTicketsPrice,
		"SelectBlocksTimeListingByLimit": internal.SelectBlocksTimeListingByLimit,
		"SelectSBitsRange":               internal.SelectSBitsRange,
		"MakeSelectTreasuryIOStatement":  internal.MakeSelectTreasuryIOStatement("day"),
	}
	for name, sqlStr := range queries {
		if !strings.Contains(strings.ToLower(sqlStr), "is_mainchain") {
			t.Errorf("%s missing is_mainchain predicate:\n%s", name, sqlStr)
		}
	}
}

func TestTicketSanityChecksScanSQLNull(t *testing.T) {
	db := sql.OpenDB(&stubConnector{
		queryFn: func(_ context.Context, _ string, _ []driver.NamedValue) (driver.Rows, error) {
			return &stubRows{
				cols: []string{"id", "spend_height", "spend_tx_db_id"},
				data: [][]driver.Value{{int64(42), nil, nil}},
			}, nil
		},
	})
	defer db.Close()

	ids, heights, txIDs, err := CheckUnspentTicketsWithSpendInfo(context.Background(), db)
	if err != nil {
		t.Fatalf("CheckUnspentTicketsWithSpendInfo failed on NULL columns: %v", err)
	}
	if len(ids) != 1 || ids[0] != 42 || heights[0] != 0 || txIDs[0] != 0 {
		t.Fatalf("unexpected unspent scan result: ids=%v heights=%v txIDs=%v", ids, heights, txIDs)
	}

	ids, heights, txIDs, err = CheckSpentTicketsWithoutSpendInfo(context.Background(), db)
	if err != nil {
		t.Fatalf("CheckSpentTicketsWithoutSpendInfo failed on NULL columns: %v", err)
	}
	if len(ids) != 1 || ids[0] != 42 || heights[0] != 0 || txIDs[0] != 0 {
		t.Fatalf("unexpected spent scan result: ids=%v heights=%v txIDs=%v", ids, heights, txIDs)
	}
}

func TestDeindexReturnsNonNotExistErrors(t *testing.T) {
	// "does not exist" errors must still be ignored and return nil.
	notExistDB := sql.OpenDB(&stubConnector{
		execFn: func(_ context.Context, _ string, _ []driver.NamedValue) (driver.Result, error) {
			return nil, errors.New(`pq: index "idx_foo" does not exist`)
		},
	})
	defer notExistDB.Close()
	pgbOK := &ChainDB{db: notExistDB}
	if err := pgbOK.DeindexAll(); err != nil {
		t.Fatalf("DeindexAll should ignore does-not-exist errors, got %v", err)
	}
	if err := pgbOK.DeindexTicketsTable(); err != nil {
		t.Fatalf("DeindexTicketsTable should ignore does-not-exist errors, got %v", err)
	}
	if err := pgbOK.DeindexAddressTable(); err != nil {
		t.Fatalf("DeindexAddressTable should ignore does-not-exist errors, got %v", err)
	}

	// Non-"does not exist" DB errors must be returned instead of swallowed.
	permErr := errors.New("pq: permission denied")
	failDB := sql.OpenDB(&stubConnector{
		execFn: func(_ context.Context, _ string, _ []driver.NamedValue) (driver.Result, error) {
			return nil, permErr
		},
	})
	defer failDB.Close()
	pgbFail := &ChainDB{db: failDB}
	if err := pgbFail.DeindexAll(); !errors.Is(err, permErr) {
		t.Fatalf("DeindexAll swallowed non-not-exist error: got %v", err)
	}
	if err := pgbFail.DeindexTicketsTable(); !errors.Is(err, permErr) {
		t.Fatalf("DeindexTicketsTable swallowed non-not-exist error: got %v", err)
	}
	if err := pgbFail.DeindexAddressTable(); !errors.Is(err, permErr) {
		t.Fatalf("DeindexAddressTable swallowed non-not-exist error: got %v", err)
	}
}

func TestUpgradeSchema0to1CompositeAddressIndex(t *testing.T) {
	var executed []string
	db := sql.OpenDB(&stubConnector{
		execFn: func(_ context.Context, query string, _ []driver.NamedValue) (driver.Result, error) {
			executed = append(executed, query)
			return driver.RowsAffected(1), nil
		},
	})
	defer db.Close()

	u := &Upgrader{db: db}
	done, err := u.compatVersion2Upgrades(NewDatabaseVersion(2, 0, 0), *targetDatabaseVersion)
	if err != nil {
		t.Fatalf("compatVersion2Upgrades(2.0.0 -> %v) error: %v", targetDatabaseVersion, err)
	}
	if !done {
		t.Fatalf("compatVersion2Upgrades(2.0.0 -> %v) returned done=false", targetDatabaseVersion)
	}

	want := []string{
		internal.IndexAddressTableOnAddressBlockTime,
		internal.DeindexAddressTableOnAddress,
		internal.DeindexBlockTimeOnTableAddress,
		internal.SetDBSchemaVersion,
		internal.SetDBMaintenanceVersion,
	}
	if len(executed) != len(want) {
		t.Fatalf("executed %d SQL statements (%v), want %d (%v)", len(executed), executed, len(want), want)
	}
	for i := range want {
		if executed[i] != want[i] {
			t.Errorf("SQL[%d] = %q, want %q", i, executed[i], want[i])
		}
	}

	if _, ok := internal.IndexDescriptions[internal.IndexOfAddressTableOnAddressBlockTime]; !ok {
		t.Errorf("IndexDescriptions missing %s", internal.IndexOfAddressTableOnAddressBlockTime)
	}
	if _, ok := internal.IndexDescriptions[internal.IndexOfAddressTableOnAddress]; ok {
		t.Errorf("IndexDescriptions still contains obsolete %s", internal.IndexOfAddressTableOnAddress)
	}
	if _, ok := internal.IndexDescriptions[internal.IndexOfAddressTableOnBlockTime]; ok {
		t.Errorf("IndexDescriptions still contains obsolete %s", internal.IndexOfAddressTableOnBlockTime)
	}
}
