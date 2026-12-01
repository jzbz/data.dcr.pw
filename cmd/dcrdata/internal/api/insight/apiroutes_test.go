// Copyright (c) 2019-2021, The Decred developers
// See LICENSE for details.

package insight

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/decred/dcrd/chaincfg/chainhash"
	"github.com/decred/dcrd/chaincfg/v3"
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

type insightMempoolStub struct {
	fn func(addr string) (*txhelpers.AddressOutpoints, int64, error)
}

func (s *insightMempoolStub) UnconfirmedTxnsForAddress(addr string) (*txhelpers.AddressOutpoints, int64, error) {
	return s.fn(addr)
}

func TestGetAddressesTxnOutputPanicUnlockAndNilUnconfirmed(t *testing.T) {
	const addr = "DsZQaCQES5vh3JmcyyFokJYz3aSw8Sm1dsQ"

	// 1. Panic inside AddressUTXO must release inflightLimiter instead of deadlocking.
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

	if !iapi.inflightLimiter.TryLock() {
		t.Fatal("inflightLimiter remained locked after panic in AddressUTXO")
	}
	iapi.inflightLimiter.Unlock()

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
