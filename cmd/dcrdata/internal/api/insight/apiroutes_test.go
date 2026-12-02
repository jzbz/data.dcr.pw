// Copyright (c) 2019-2021, The Decred developers
// See LICENSE for details.

package insight

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/decred/dcrd/chaincfg/chainhash"
	"github.com/decred/dcrd/chaincfg/v3"
	chainjson "github.com/decred/dcrd/rpc/jsonrpc/types/v4"
	"github.com/decred/dcrd/wire"
	"github.com/go-chi/chi/v5"

	m "github.com/decred/dcrdata/cmd/dcrdata/internal/middleware"
	apitypes "github.com/decred/dcrdata/v8/api/types"
	"github.com/decred/dcrdata/v8/db/dbtypes"
	"github.com/decred/dcrdata/v8/txhelpers"
)

func Test_dateFromStr(t *testing.T) {
	ymdFormat := "2006-01-02"
	today := time.Now().UTC().Truncate(24 * time.Hour)
	tests := []struct {
		testName    string
		dateStr     string
		wantDate    time.Time
		wantIsToday bool
		wantErr     bool
	}{
		{
			testName:    "ok not today",
			dateStr:     "2018-04-18",
			wantDate:    time.Unix(1524009600, 0).UTC(),
			wantIsToday: false,
			wantErr:     false,
		},
		{
			testName:    "ok today",
			dateStr:     today.Format(ymdFormat),
			wantDate:    today,
			wantIsToday: true,
			wantErr:     false,
		},
		{
			testName:    "invalid date string",
			dateStr:     "da future",
			wantDate:    time.Time{},
			wantIsToday: false,
			wantErr:     true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.testName, func(t *testing.T) {
			gotDate, gotIsToday, err := dateFromStr(ymdFormat, tt.dateStr)
			if (err != nil) != tt.wantErr {
				t.Errorf("dateFromStr() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if !reflect.DeepEqual(gotDate, tt.wantDate) {
				t.Errorf("dateFromStr() gotDate = %v, want %v", gotDate, tt.wantDate)
			}
			if gotIsToday != tt.wantIsToday {
				t.Errorf("dateFromStr() gotIsToday = %v, want %v", gotIsToday, tt.wantIsToday)
			}
		})
	}
}

func Test_fromToForSlice(t *testing.T) {
	type args struct {
		from        int64
		to          int64
		sliceLength int64
		txLimit     int64
	}
	tests := []struct {
		testName  string
		args      args
		wantStart int64
		wantEnd   int64
		wantErr   bool
	}{
		{
			testName: "ok",
			args: args{
				from:        0,
				to:          1,
				sliceLength: 2,
				txLimit:     1000,
			},
			wantStart: 0,
			wantEnd:   2,
			wantErr:   false,
		},
		{
			testName: "ok, high to",
			args: args{
				from:        0,
				to:          3,
				sliceLength: 2,
				txLimit:     1000,
			},
			wantStart: 0,
			wantEnd:   2,
			wantErr:   false,
		},
		{
			testName: "ok, high to (edge)",
			args: args{
				from:        0,
				to:          2,
				sliceLength: 2,
				txLimit:     1000,
			},
			wantStart: 0,
			wantEnd:   2,
			wantErr:   false,
		},
		{
			testName: "ok, at limit",
			args: args{
				from:        0,
				to:          999,
				sliceLength: 1000,
				txLimit:     1000,
			},
			wantStart: 0,
			wantEnd:   1000,
			wantErr:   false,
		},
		{
			testName: "ok, one element",
			args: args{
				from:        1,
				to:          1,
				sliceLength: 2,
				txLimit:     1000,
			},
			wantStart: 1,
			wantEnd:   2,
			wantErr:   false,
		},
		{
			testName: "ok, high from",
			args: args{
				from:        1,
				to:          1,
				sliceLength: 1,
				txLimit:     1000,
			},
			wantStart: 0,
			wantEnd:   1,
			wantErr:   false,
		},
		{
			testName: "ok, low to",
			args: args{
				from:        6,
				to:          1,
				sliceLength: 20,
				txLimit:     1000,
			},
			wantStart: 6,
			wantEnd:   7,
			wantErr:   false,
		},
		{
			testName: "empty slice",
			args: args{
				from:        1,
				to:          1,
				sliceLength: 0,
				txLimit:     1000,
			},
			wantStart: 0,
			wantEnd:   0,
			wantErr:   true,
		},
		{
			testName: "over limit",
			args: args{
				from:        1,
				to:          20,
				sliceLength: 200,
				txLimit:     10,
			},
			wantStart: 1,
			wantEnd:   21,
			wantErr:   true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.testName, func(t *testing.T) {
			start, end, err := fromToForSlice(tt.args.from, tt.args.to, tt.args.sliceLength, tt.args.txLimit)
			if (err != nil) != tt.wantErr {
				t.Errorf("fromToForSlice() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if start != tt.wantStart {
				t.Errorf("fromToForSlice() start = %v, want %v", start, tt.wantStart)
			}
			if end != tt.wantEnd {
				t.Errorf("fromToForSlice() end = %v, want %v", end, tt.wantEnd)
			}
		})
	}
}

func Test_removeSliceElements(t *testing.T) {
	type outSlice []*apitypes.AddressTxnOutput
	type args struct {
		txOuts outSlice
		inds   []int
	}
	tests := []struct {
		name string
		args args
		want outSlice
	}{
		{
			name: "ok out of range inds",
			args: args{
				txOuts: outSlice{{Address: "i0"}},
				inds:   []int{6},
			},
			want: outSlice{{Address: "i0"}},
		},
		{
			name: "ok two inds",
			args: args{
				txOuts: outSlice{{Address: "i0"}, {Address: "i1"}, {Address: "i2"},
					{Address: "i3"}, {Address: "i4"}, {Address: "i5"}, {Address: "i6"}},
				inds: []int{1, 6},
			},
			want: outSlice{{Address: "i0"}, {Address: "i5"}, {Address: "i2"},
				{Address: "i3"}, {Address: "i4"}}, // [6] removed, then [1] overwritten with [5]
		},
		{
			name: "ok emptied slice",
			args: args{
				txOuts: outSlice{{Address: "i0"}},
				inds:   []int{0},
			},
			want: outSlice{},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := removeSliceElements(tt.args.txOuts, tt.args.inds)
			if len(got) != len(tt.want) {
				t.Errorf("removeSliceElements() = %v, want %v", got, tt.want)
			}
			for i := range got {
				t.Logf("got[i]: %v", got[i])
				if got[i].Address != tt.want[i].Address {
					t.Errorf("got[%[1]d].Address = %[2]v, want[%[1]d].Address = %[3]v",
						i, got[i].Address, tt.want[i].Address)
				}
			}
		})
	}
}

type insightBlockDataStub struct {
	BlockDataSource
	height   int64
	utxoFn   func(ctx context.Context, addr string) ([]*dbtypes.AddressTxnOutput, bool, error)
	addrTxFn func(ctx context.Context, addrs []string, recent int64) ([]chainhash.Hash, []chainhash.Hash, error)
	balFn    func(ctx context.Context, addr string) (*dbtypes.AddressBalance, bool, error)
	rawTxFn  func(ctx context.Context, txid *chainhash.Hash) (*chainjson.TxRawResult, error)
	blkSumFn func(ctx context.Context, min, max int64, limit int) ([]dbtypes.BlockDataBasic, error)
}

func (s *insightBlockDataStub) Height() int64 { return s.height }
func (s *insightBlockDataStub) AddressUTXO(ctx context.Context, addr string) ([]*dbtypes.AddressTxnOutput, bool, error) {
	return s.utxoFn(ctx, addr)
}
func (s *insightBlockDataStub) InsightAddressTransactions(ctx context.Context, addrs []string, recent int64) ([]chainhash.Hash, []chainhash.Hash, error) {
	if s.addrTxFn != nil {
		return s.addrTxFn(ctx, addrs, recent)
	}
	return nil, nil, nil
}
func (s *insightBlockDataStub) AddressBalance(ctx context.Context, addr string) (*dbtypes.AddressBalance, bool, error) {
	if s.balFn != nil {
		return s.balFn(ctx, addr)
	}
	return &dbtypes.AddressBalance{}, false, nil
}
func (s *insightBlockDataStub) GetRawTransactionVerbose(ctx context.Context, txid *chainhash.Hash) (*chainjson.TxRawResult, error) {
	if s.rawTxFn != nil {
		return s.rawTxFn(ctx, txid)
	}
	return &chainjson.TxRawResult{Txid: txid.String()}, nil
}
func (s *insightBlockDataStub) BlockSummaryTimeRange(ctx context.Context, min, max int64, limit int) ([]dbtypes.BlockDataBasic, error) {
	if s.blkSumFn != nil {
		return s.blkSumFn(ctx, min, max, limit)
	}
	return nil, nil
}
func (s *insightBlockDataStub) SpendDetailsForFundingTx(context.Context, string) ([]*apitypes.SpendByFundingHash, error) {
	return nil, nil
}

type insightMempoolStub struct {
	fn func(addr string) (*txhelpers.AddressOutpoints, int64, error)
}

func (s *insightMempoolStub) UnconfirmedTxnsForAddress(addr string) (*txhelpers.AddressOutpoints, int64, error) {
	return s.fn(addr)
}

func TestGetAddressesTxnOutputPanicUnlockAndNilUnconfirmed(t *testing.T) {
	const addr = "DsZQaCQES5vh3JmcyyFokJYz3aSw8Sm1dsQ"

	// 1. Panic inside AddressUTXO must release utxoSem instead of leaking a slot.
	panicBlockData := &insightBlockDataStub{
		height: 100,
		utxoFn: func(context.Context, string) ([]*dbtypes.AddressTxnOutput, bool, error) {
			panic("simulated AddressUTXO panic")
		},
	}
	iapi := NewInsightAPI(nil, panicBlockData, chaincfg.MainNetParams(), &insightMempoolStub{
		fn: func(string) (*txhelpers.AddressOutpoints, int64, error) { return nil, 0, nil },
	}, "", nil)

	mux := chi.NewRouter()
	mux.With(m.AddressPathCtxN(1)).Get("/addr/{address}/utxo", iapi.getAddressesTxnOutput)

	func() {
		defer func() { _ = recover() }()
		mux.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/addr/"+addr+"/utxo", nil))
	}()

	if got := len(iapi.utxoSem); got != 0 {
		t.Fatalf("utxoSem leaked %d slots after panic in AddressUTXO", got)
	}

	// 2. Nil unconfirmedTxnOutputs from mempool must not panic at PrevOuts loop.
	okBlockData := &insightBlockDataStub{
		height: 100,
		utxoFn: func(context.Context, string) ([]*dbtypes.AddressTxnOutput, bool, error) {
			return []*dbtypes.AddressTxnOutput{}, false, nil
		},
	}
	iapi.BlockData = okBlockData
	rr := httptest.NewRecorder()
	mux.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/addr/"+addr+"/utxo", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200 OK with nil unconfirmedTxnOutputs, got %d: %s", rr.Code, rr.Body.String())
	}
}

func TestGetAddressInfoUnconfirmedSelfChangeBalance(t *testing.T) {
	const addr = "DsZQaCQES5vh3JmcyyFokJYz3aSw8Sm1dsQ"

	// Previous funding tx: 10 DCR (1_000_000_000 atoms) in vout 0.
	prevTx := wire.NewMsgTx()
	prevTx.AddTxOut(&wire.TxOut{Value: 1_000_000_000})
	prevHash := prevTx.TxHash()

	// Unconfirmed tx spends prevHash:0 (10 DCR) and returns 1 DCR + 2 DCR
	// change outputs back to the same address -> net delta = -7 DCR (-700_000_000).
	spendTx := wire.NewMsgTx()
	spendTx.AddTxIn(&wire.TxIn{PreviousOutPoint: wire.OutPoint{Hash: prevHash, Index: 0}})
	spendTx.AddTxOut(&wire.TxOut{Value: 100_000_000})
	spendTx.AddTxOut(&wire.TxOut{Value: 200_000_000})
	spendHash := spendTx.TxHash()

	addrOuts := &txhelpers.AddressOutpoints{
		Address: addr,
		Outpoints: []*wire.OutPoint{
			{Hash: spendHash, Index: 0},
			{Hash: spendHash, Index: 1},
		},
		PrevOuts: []txhelpers.PrevOut{
			{PreviousOutpoint: &wire.OutPoint{Hash: prevHash, Index: 0}, TxSpending: spendHash, InputIndex: 0},
		},
		TxnsStore: txhelpers.TxnsStore{
			prevHash:  &txhelpers.TxWithBlockData{Tx: prevTx, BlockHeight: 50},
			spendHash: &txhelpers.TxWithBlockData{Tx: spendTx, BlockHeight: 0},
		},
	}

	iapi := NewInsightAPI(nil, &insightBlockDataStub{height: 100}, chaincfg.MainNetParams(), &insightMempoolStub{
		fn: func(string) (*txhelpers.AddressOutpoints, int64, error) { return addrOuts, 1, nil },
	}, "", apitypes.NewStatus(100, 1, 1, "test", "mainnet"))

	mux := chi.NewRouter()
	mux.With(m.AddressPathCtxN(1), AddressCommandCtx).Get("/addr/{address}/{command}", iapi.getAddressInfo)

	rr := httptest.NewRecorder()
	mux.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/addr/"+addr+"/unconfirmedBalance", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d: %s", rr.Code, rr.Body.String())
	}
	if got := strings.TrimSpace(rr.Body.String()); got != "-700000000" {
		t.Fatalf("unconfirmedBalanceSat = %s, want -700000000", got)
	}
}

func TestGetAddressesTxnPaginationTimeAndBlockSummaryMoreTs(t *testing.T) {
	const addr = "DsZQaCQES5vh3JmcyyFokJYz3aSw8Sm1dsQ"

	unconfTx := wire.NewMsgTx()
	unconfTx.AddTxOut(&wire.TxOut{Value: 100})
	unconfHash := unconfTx.TxHash()

	confTx := wire.NewMsgTx()
	confTx.AddTxOut(&wire.TxOut{Value: 200})
	confHash := confTx.TxHash()

	const unconfTime = int64(1700000999)
	const confTime = int64(1600000123)

	stub := &insightBlockDataStub{
		height: 100,
		addrTxFn: func(context.Context, []string, int64) ([]chainhash.Hash, []chainhash.Hash, error) {
			return []chainhash.Hash{confHash}, nil, nil
		},
		rawTxFn: func(_ context.Context, txid *chainhash.Hash) (*chainjson.TxRawResult, error) {
			if txid.IsEqual(&confHash) {
				return &chainjson.TxRawResult{Txid: confHash.String(), Time: confTime, Blocktime: confTime, Confirmations: 10}, nil
			}
			return &chainjson.TxRawResult{Txid: unconfHash.String(), Time: 0}, nil
		},
		blkSumFn: func(context.Context, int64, int64, int) ([]dbtypes.BlockDataBasic, error) {
			return []dbtypes.BlockDataBasic{
				{Height: 102, Time: dbtypes.TimeDef{T: time.Unix(1700000300, 0).UTC()}},
				{Height: 101, Time: dbtypes.TimeDef{T: time.Unix(1700000200, 0).UTC()}},
				{Height: 100, Time: dbtypes.TimeDef{T: time.Unix(1700000100, 0).UTC()}},
			}, nil
		},
	}
	mp := &insightMempoolStub{
		fn: func(string) (*txhelpers.AddressOutpoints, int64, error) {
			return &txhelpers.AddressOutpoints{
				Address:   addr,
				Outpoints: []*wire.OutPoint{{Hash: unconfHash, Index: 0}},
				TxnsStore: txhelpers.TxnsStore{
					unconfHash: &txhelpers.TxWithBlockData{Tx: unconfTx, BlockHeight: 0, MemPoolTime: unconfTime},
				},
			}, 1, nil
		},
	}
	iapi := NewInsightAPI(nil, stub, chaincfg.MainNetParams(), mp, "", apitypes.NewStatus(100, 1, 1, "test", "mainnet"))

	// 1. Paginating with from=1&to=2 selects the confirmed tx; its timestamp must NOT be overwritten by unconfTime.
	mux := chi.NewRouter()
	mux.With(m.AddressPathCtxN(10), FromToPaginationCtx).Get("/addrs/{address}/txs", iapi.getAddressesTxn)
	mux.With(BlockDateLimitQueryCtx).Get("/blocks", iapi.getBlockSummaryByTime)

	rr := httptest.NewRecorder()
	mux.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/addrs/"+addr+"/txs?from=1&to=2&noAsm=1&noScriptSig=1&noSpent=1", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("getAddressesTxn status = %d: %s", rr.Code, rr.Body.String())
	}
	var txResp struct {
		Items []apitypes.InsightTx `json:"items"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &txResp); err != nil {
		t.Fatalf("unmarshal txResp: %v", err)
	}
	if len(txResp.Items) != 1 || txResp.Items[0].Time != confTime {
		t.Fatalf("confirmed tx time corrupted by pagination offset: got %+v, want Time=%d", txResp.Items, confTime)
	}

	// 2. getBlockSummaryByTime with limit=2 must populate Pagination.MoreTs with oldest returned block time (1700000200), not 0.
	rr2 := httptest.NewRecorder()
	mux.ServeHTTP(rr2, httptest.NewRequest(http.MethodGet, "/blocks?blockDate=2023-11-14&limit=2", nil))
	if rr2.Code != http.StatusOK {
		t.Fatalf("getBlockSummaryByTime status = %d: %s", rr2.Code, rr2.Body.String())
	}
	var blkResp apitypes.InsightBlocksSummaryResult
	if err := json.Unmarshal(rr2.Body.Bytes(), &blkResp); err != nil {
		t.Fatalf("unmarshal blkResp: %v", err)
	}
	if !blkResp.Pagination.More || blkResp.Pagination.MoreTs != 1700000200 {
		t.Fatalf("unexpected Pagination: got More=%v MoreTs=%d, want More=true MoreTs=1700000200",
			blkResp.Pagination.More, blkResp.Pagination.MoreTs)
	}
}

func TestGetAddressesTxnOutputReconciliation(t *testing.T) {
	const addr = "DsZQaCQES5vh3JmcyyFokJYz3aSw8Sm1dsQ"

	txConfirmedKept := wire.NewMsgTx()
	txConfirmedKept.AddTxOut(&wire.TxOut{Value: 100})
	hashKept := txConfirmedKept.TxHash()

	txConfirmedSpent := wire.NewMsgTx()
	txConfirmedSpent.AddTxOut(&wire.TxOut{Value: 200})
	hashSpent := txConfirmedSpent.TxHash()

	txUnconfNew := wire.NewMsgTx()
	txUnconfNew.AddTxOut(&wire.TxOut{Value: 300})
	hashUnconfNew := txUnconfNew.TxHash()

	txSpender := wire.NewMsgTx()
	txSpender.AddTxIn(&wire.TxIn{PreviousOutPoint: wire.OutPoint{Hash: hashSpent, Index: 0}})
	hashSpender := txSpender.TxHash()

	stub := &insightBlockDataStub{
		height: 100,
		utxoFn: func(context.Context, string) ([]*dbtypes.AddressTxnOutput, bool, error) {
			return []*dbtypes.AddressTxnOutput{
				{Address: addr, TxHash: dbtypes.ChainHash(hashKept), Vout: 0, Atoms: 100, Height: 90},
				{Address: addr, TxHash: dbtypes.ChainHash(hashSpent), Vout: 0, Atoms: 200, Height: 95},
			}, false, nil
		},
	}
	mp := &insightMempoolStub{
		fn: func(string) (*txhelpers.AddressOutpoints, int64, error) {
			return &txhelpers.AddressOutpoints{
				Address: addr,
				Outpoints: []*wire.OutPoint{
					{Hash: hashKept, Index: 0},      // duplicate of confirmed UTXO
					{Hash: hashUnconfNew, Index: 0}, // new unconfirmed UTXO
				},
				PrevOuts: []txhelpers.PrevOut{
					{PreviousOutpoint: &wire.OutPoint{Hash: hashSpent, Index: 0}, TxSpending: hashSpender, InputIndex: 0},
				},
				TxnsStore: txhelpers.TxnsStore{
					hashKept:      &txhelpers.TxWithBlockData{Tx: txConfirmedKept, BlockHeight: 0, MemPoolTime: 10},
					hashUnconfNew: &txhelpers.TxWithBlockData{Tx: txUnconfNew, BlockHeight: 0, MemPoolTime: 20},
					hashSpender:   &txhelpers.TxWithBlockData{Tx: txSpender, BlockHeight: 0, MemPoolTime: 30},
				},
			}, 2, nil
		},
	}
	iapi := NewInsightAPI(nil, stub, chaincfg.MainNetParams(), mp, "", nil)
	mux := chi.NewRouter()
	mux.With(m.AddressPathCtxN(1)).Get("/addr/{address}/utxo", iapi.getAddressesTxnOutput)

	rr := httptest.NewRecorder()
	mux.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/addr/"+addr+"/utxo", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rr.Code, rr.Body.String())
	}
	var got []apitypes.AddressTxnOutput
	if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("expected 2 UTXOs (unconfNew + confirmedKept), got %d: %+v", len(got), got)
	}
	if got[0].TxnID != hashUnconfNew.String() || got[1].TxnID != hashKept.String() {
		t.Fatalf("unexpected UTXOs: got [%s, %s], want [%s, %s]",
			got[0].TxnID, got[1].TxnID, hashUnconfNew.String(), hashKept.String())
	}
}

func TestPostAddrsTxsCtxOmitsMissingTo(t *testing.T) {
	var gotTo int64
	var gotHasTo bool
	handler := PostAddrsTxsCtxN(5)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotTo, gotHasTo = GetToCtx(r)
		w.WriteHeader(http.StatusOK)
	}))

	req := httptest.NewRequest(http.MethodPost, "/addrs/txs",
		strings.NewReader(`{"addrs":"DsZQaCQES5vh3JmcyyFokJYz3aSw8Sm1dsQ"}`))
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rr.Code, rr.Body.String())
	}
	if gotHasTo {
		t.Fatalf("expected ctxTo to be unset when omitted in POST /addrs/txs, got to=%d ok=true", gotTo)
	}
}

func TestInsightConcurrencyCapsAndInflight503(t *testing.T) {
	const addr = "DsZQaCQES5vh3JmcyyFokJYz3aSw8Sm1dsQ"
	stub := &insightBlockDataStub{
		height: 100,
		utxoFn: func(context.Context, string) ([]*dbtypes.AddressTxnOutput, bool, error) {
			return []*dbtypes.AddressTxnOutput{}, false, nil
		},
	}
	mp := &insightMempoolStub{
		fn: func(string) (*txhelpers.AddressOutpoints, int64, error) { return nil, 0, nil },
	}
	iapi := NewInsightAPI(nil, stub, chaincfg.MainNetParams(), mp, "", nil)
	mux := chi.NewRouter()
	mux.With(m.AddressPathCtxN(1)).Get("/addr/{address}/utxo", iapi.getAddressesTxnOutput)
	mux.With(m.AddressPathCtxN(1)).Get("/addrs/{address}/txs", iapi.getAddressesTxn)

	// Saturated utxoSem returns 503 immediately instead of blocking.
	for range maxConcurrentUTXOReqs {
		iapi.utxoSem <- struct{}{}
	}
	rr := httptest.NewRecorder()
	mux.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/addr/"+addr+"/utxo", nil))
	for range maxConcurrentUTXOReqs {
		<-iapi.utxoSem
	}
	if rr.Code != http.StatusServiceUnavailable {
		t.Fatalf("saturated utxoSem status = %d, want 503", rr.Code)
	}

	// Reaching inflightUTXOLimit returns 503 immediately instead of blocking.
	iapi.inflightUTXOs = inflightUTXOLimit
	rr = httptest.NewRecorder()
	mux.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/addr/"+addr+"/utxo", nil))
	iapi.inflightUTXOs = 0
	if rr.Code != http.StatusServiceUnavailable {
		t.Fatalf("inflightUTXOLimit status = %d, want 503", rr.Code)
	}

	// Saturated addrsTxSem returns 503 immediately.
	for range maxConcurrentAddrsTxReqs {
		iapi.addrsTxSem <- struct{}{}
	}
	rr = httptest.NewRecorder()
	mux.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/addrs/"+addr+"/txs", nil))
	for range maxConcurrentAddrsTxReqs {
		<-iapi.addrsTxSem
	}
	if rr.Code != http.StatusServiceUnavailable {
		t.Fatalf("saturated addrsTxSem status = %d, want 503", rr.Code)
	}
}
