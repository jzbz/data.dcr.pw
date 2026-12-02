// Copyright (c) 2026, The Decred developers
// See LICENSE for details.

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/decred/dcrd/chaincfg/chainhash"
	"github.com/decred/dcrd/chaincfg/v3"
	"github.com/go-chi/chi/v5"

	m "github.com/decred/dcrdata/cmd/dcrdata/internal/middleware"
	apitypes "github.com/decred/dcrdata/v8/api/types"
	"github.com/decred/dcrdata/v8/db/dbtypes"
)

// stubDataSource implements only the DataSource methods exercised by these
// tests; calling any other method panics on the nil embedded interface.
type stubDataSource struct {
	DataSource
	poolInfoRangeCalls int
	poolValSizeCalls   int
	addrRows           []*dbtypes.AddressRowCompact
}

func (s *stubDataSource) GetPoolInfoRange(_ context.Context, idx0, idx1 int) []apitypes.TicketPoolInfo {
	s.poolInfoRangeCalls++
	tpis := make([]apitypes.TicketPoolInfo, 0, idx1-idx0+1)
	for h := idx0; h <= idx1; h++ {
		tpis = append(tpis, apitypes.TicketPoolInfo{Height: uint32(h)})
	}
	return tpis
}

func (s *stubDataSource) GetPoolValAndSizeRange(_ context.Context, idx0, idx1 int) ([]float64, []uint32) {
	s.poolValSizeCalls++
	n := idx1 - idx0 + 1
	return make([]float64, n), make([]uint32, n)
}

func (s *stubDataSource) AddressRowsCompact(context.Context, string) ([]*dbtypes.AddressRowCompact, error) {
	return s.addrRows, nil
}

func (s *stubDataSource) GetBlockSizeRange(_ context.Context, idx0, idx1 int) ([]int32, error) {
	n := idx1 - idx0 + 1
	sizes := make([]int32, n)
	for i := range sizes {
		sizes[i] = int32(idx0 + i + 100)
	}
	return sizes, nil
}

func TestExistsMaskToBools(t *testing.T) {
	tests := []struct {
		name    string
		mask    string
		n       int
		want    []bool
		wantErr bool
	}{
		{"empty", "", 2, []bool{false, false}, false},
		{"one byte", "05", 3, []bool{true, false, true}, false},
		{"eight bytes", "0100000000000080", 64, func() []bool {
			b := make([]bool, 64)
			b[0], b[63] = true, true
			return b
		}(), false},
		{"nine bytes", "010000000000000000", 1, nil, true},
		{"bad hex", "zz", 1, nil, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := existsMaskToBools(tt.mask, tt.n)
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("got %v, want %v", got, tt.want)
			}
		})
	}
}

func TestTicketPoolInfoRange(t *testing.T) {
	ds := &stubDataSource{}
	app := &appContext{DataSource: ds}
	mux := chi.NewRouter()
	mux.With(m.BlockIndex0PathCtx, m.BlockIndexPathCtx).Get("/r/{idx0}/{idx}", app.getTicketPoolInfoRange)

	tests := []struct {
		name       string
		path       string
		wantCode   int
		wantArrays bool // TicketPoolValsAndSizes rather than []TicketPoolInfo
	}{
		{"omitted", "/r/10/20", http.StatusOK, false},
		{"arrays=true", "/r/10/20?arrays=true", http.StatusOK, true},
		{"arrays=false", "/r/10/20?arrays=false", http.StatusOK, false},
		{"arrays invalid", "/r/10/20?arrays=maybe", http.StatusBadRequest, false},
		{"objects at limit", fmt.Sprintf("/r/0/%d", maxBlockRangeCount-1), http.StatusOK, false},
		{"objects over limit", fmt.Sprintf("/r/0/%d", maxBlockRangeCount), http.StatusBadRequest, false},
		{"arrays over limit", fmt.Sprintf("/r/0/%d?arrays=true", maxBlockRangeCount), http.StatusOK, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ds.poolInfoRangeCalls, ds.poolValSizeCalls = 0, 0
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, tt.path, nil))
			if rec.Code != tt.wantCode {
				t.Fatalf("status = %d, want %d (body %q)", rec.Code, tt.wantCode, rec.Body.String())
			}
			if tt.wantCode != http.StatusOK {
				if ds.poolInfoRangeCalls+ds.poolValSizeCalls != 0 {
					t.Errorf("rejected request reached the data source")
				}
				return
			}
			if tt.wantArrays {
				var resp apitypes.TicketPoolValsAndSizes
				if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || ds.poolValSizeCalls != 1 {
					t.Errorf("expected arrays form: err=%v calls=%d", err, ds.poolValSizeCalls)
				}
				return
			}
			var resp []apitypes.TicketPoolInfo
			if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || ds.poolInfoRangeCalls != 1 {
				t.Errorf("expected object form: err=%v calls=%d", err, ds.poolInfoRangeCalls)
			}
		})
	}
}

// flushCounter counts calls to Flush on a ResponseRecorder.
type flushCounter struct {
	*httptest.ResponseRecorder
	flushes int
}

func (f *flushCounter) Flush() {
	f.flushes++
	f.ResponseRecorder.Flush()
}

func TestAddressIoCsv(t *testing.T) {
	const numRows = 2500
	rows := make([]*dbtypes.AddressRowCompact, numRows)
	for i := range rows {
		rows[i] = &dbtypes.AddressRowCompact{
			TxBlockTime:    int64(i),
			TxVinVoutIndex: uint32(i),
			ValidMainChain: true,
			IsFunding:      i%2 == 0,
			Value:          uint64(i) * 1e8,
		}
	}
	app := &appContext{
		DataSource: &stubDataSource{addrRows: rows},
		Params:     chaincfg.MainNetParams(),
		Status:     apitypes.NewStatus(1, 0, 0, "", "mainnet"),
	}
	mux := chi.NewRouter()
	mux.With(m.AddressPathCtxN(1)).Get("/io/{address}", app.addressIoCsvNoCR)

	w := &flushCounter{ResponseRecorder: httptest.NewRecorder()}
	mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/io/Dcur2mcGjmENx4DhNqDctW5wJCVyT3Qeqkx", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, body %q", w.Code, w.Body.String())
	}
	body := w.Body.String()
	if !strings.HasSuffix(body, "\n") {
		t.Fatalf("body does not end with a newline")
	}
	lines := strings.Split(strings.TrimSuffix(body, "\n"), "\n")
	if len(lines) != numRows+1 {
		t.Fatalf("got %d lines, want %d", len(lines), numRows+1)
	}
	zeroHash := dbtypes.ChainHash{}.String()
	if want := zeroHash + ",-1,2499,1,2499,2499,Regular,"; lines[numRows] != want {
		t.Errorf("last row = %q, want %q", lines[numRows], want)
	}
	// One flush after the header, then one per 1000 rows; the remainder is
	// written when the handler returns.
	if w.flushes != 3 {
		t.Errorf("flushes = %d, want 3", w.flushes)
	}
}

type trimmedTxStub struct {
	DataSource
	calls int
}

func (s *trimmedTxStub) GetTrimmedTransaction(_ context.Context, txid *chainhash.Hash) *apitypes.TrimmedTx {
	s.calls++
	return &apitypes.TrimmedTx{TxID: txid.String()}
}

func TestBatchTxnsConcurrencyLimit(t *testing.T) {
	ds := &trimmedTxStub{}
	app := &appContext{DataSource: ds}
	handler := m.PostTxnsCtx(http.HandlerFunc(app.getDecodedTransactions))

	txids := []string{chainhash.Hash{1}.String(), chainhash.Hash{2}.String()}
	body, err := json.Marshal(apitypes.Txns{Transactions: txids})
	if err != nil {
		t.Fatal(err)
	}
	post := func(ctx context.Context) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/txs/trimmed",
			strings.NewReader(string(body))).WithContext(ctx)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	// With every slot taken, a request whose context ends gets 503 without
	// fetching anything.
	for range maxConcurrentBatchTxns {
		batchTxnsSem <- struct{}{}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	rec := post(ctx)
	for range maxConcurrentBatchTxns {
		<-batchTxnsSem
	}
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status with all slots taken = %d, want 503", rec.Code)
	}
	if ds.calls != 0 {
		t.Fatalf("GetTrimmedTransaction called %d times while waiting for a slot", ds.calls)
	}

	// With a free slot the request proceeds, and releases the slot after.
	rec = post(context.Background())
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body)
	}
	var got []apitypes.TrimmedTx
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got) != len(txids) || ds.calls != len(txids) {
		t.Fatalf("got %d txns with %d calls, want %d", len(got), ds.calls, len(txids))
	}
	if n := len(batchTxnsSem); n != 0 {
		t.Fatalf("%d batch slots still held after the request", n)
	}
}

func TestGetBlockRangeSteppedSizeOverflow(t *testing.T) {
	app := &appContext{DataSource: &stubDataSource{}}
	mux := chi.NewRouter()
	mux.With(m.BlockIndex0PathCtx, m.BlockIndexPathCtx, m.BlockStepPathCtx).
		Get("/r/{idx0}/{idx}/{step}/size", app.getBlockRangeSteppedSize)

	// step == math.MaxInt overflows i += step into math.MinInt on iteration 2.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/r/1/10/%d/size", math.MaxInt), nil)
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %q)", rec.Code, rec.Body.String())
	}
	var got []int32
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	if len(got) != 1 || got[0] != 101 {
		t.Fatalf("got %v, want [101]", got)
	}

	// Normal step=3 over 1..10 returns indices 0, 3, 6, 9 -> [101, 104, 107, 110].
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/r/1/10/3/size", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	got = nil
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	want := []int32{101, 104, 107, 110}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestGetBlockRangeSummaryRejectsHighTruncation(t *testing.T) {
	// On 64-bit hosts, high = (1<<32) + 5 truncates to uint32(5) <= Status.Height(100).
	const high64 = (int64(1) << 32) + 5
	if int64(int(high64)) != high64 {
		t.Skip("requires 64-bit int")
	}

	app := &appContext{
		DataSource: &stubDataSource{},
		Status:     apitypes.NewStatus(100, 0, 0, "", "mainnet"),
	}
	mux := chi.NewRouter()
	mux.With(m.BlockIndex0PathCtx, m.BlockIndexPathCtx).
		Get("/r/{idx0}/{idx}", app.getBlockRangeSummary)
	mux.With(m.BlockIndex0PathCtx, m.BlockIndexPathCtx, m.BlockStepPathCtx).
		Get("/r/{idx0}/{idx}/{step}", app.getBlockRangeSteppedSummary)

	// Without fixing uint32(high), both handlers bypass the height check;
	// getBlockRangeSteppedSummary with step=high64 even passes maxBlockRangeCount
	// and calls nil GetSummaryRangeStepped (panicking).
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, fmt.Sprintf("/r/0/%d/%d", high64, high64), nil))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("stepped summary status = %d, want 400 (body %q)", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, fmt.Sprintf("/r/%d/%d", high64-1, high64), nil))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("summary status = %d, want 400 (body %q)", rec.Code, rec.Body.String())
	}
}

func TestGetVoteVersionQueryRejectsNegativeAndOverflow(t *testing.T) {
	// -4294967291 == -(1<<32) + 5 truncates to int32(5) if parsed as 64-bit without ver < 0 check.
	for _, raw := range []string{"-1", "-4294967291"} {
		req := httptest.NewRequest(http.MethodGet, "/?version="+raw, nil)
		ver, _, err := getVoteVersionQuery(req)
		if err == nil {
			t.Fatalf("getVoteVersionQuery(version=%s) returned ver=%d, err=nil; want error", raw, ver)
		}
	}
}

func TestChartMaxPointsSnappingAndCache(t *testing.T) {
	cases := map[int]int{2: 200, 199: 200, 200: 200, 249: 200, 250: 300, 540: 500, 999: 1000, 50000: 1000}
	for in, want := range cases {
		if got := snapChartMaxPoints(in); got != want {
			t.Errorf("snapChartMaxPoints(%d) = %d, want %d", in, got, want)
		}
	}

	var dc chartDownsampleCache
	key := downsampleCacheKey{chartType: "ticket-price", bin: "day", maxPoints: 500}
	dc.set(100, key, []byte(`{"t":[1]}`))
	if got, ok := dc.get(100, key); !ok || string(got) != `{"t":[1]}` {
		t.Fatalf("cache miss at same height: ok=%v got=%q", ok, got)
	}
	if _, ok := dc.get(101, key); ok {
		t.Fatal("expected cache invalidation when block height advances")
	}
}

func TestTicketPoolDepthAndConcurrencyCaps(t *testing.T) {
	app := &appContext{
		DataSource:    &stubDataSource{},
		Status:        apitypes.NewStatus(10000, 0, 0, "", "mainnet"),
		ticketPoolSem: make(chan struct{}, maxConcurrentTicketPoolFull),
		csvSem:        make(chan struct{}, maxConcurrentCSVDownloads),
	}
	mux := chi.NewRouter()
	mux.With(m.BlockIndexOrHashPathCtx).Get("/stake/pool/b/{idxorhash}/full", app.getTicketPool)

	// Historical height older than maxTicketPoolHistoryDepth must return 400.
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/stake/pool/b/100/full", nil))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("old historical ticket pool status = %d, want 400", rec.Code)
	}

	// Saturated ticketPoolSem must return 503 immediately.
	for range maxConcurrentTicketPoolFull {
		app.ticketPoolSem <- struct{}{}
	}
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/stake/pool/b/9990/full", nil))
	for range maxConcurrentTicketPoolFull {
		<-app.ticketPoolSem
	}
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("saturated ticketPoolSem status = %d, want 503", rec.Code)
	}

	// NewFileRouter rate-limits /address/io/{address} requests from the same IP.
	fm := NewFileRouter(app, false, 1)
	var limited int
	for range 5 {
		req := httptest.NewRequest(http.MethodGet, "/address/io/invalid", nil)
		req.RemoteAddr = "192.0.2.55:1234"
		rec = httptest.NewRecorder()
		fm.ServeHTTP(rec, req)
		if rec.Code == http.StatusTooManyRequests {
			limited++
		}
	}
	if limited != 4 {
		t.Fatalf("NewFileRouter rate-limited %d of 5 requests, want 4", limited)
	}
}
