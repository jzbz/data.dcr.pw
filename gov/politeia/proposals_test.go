package politeia

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	pitypes "github.com/decred/dcrdata/gov/v6/politeia/types"
	recordsv1 "github.com/decred/politeia/politeiawww/api/records/v1"
	ticketvotev1 "github.com/decred/politeia/politeiawww/api/ticketvote/v1"
	piclient "github.com/decred/politeia/politeiawww/client"
	bolt "go.etcd.io/bbolt"
)

func TestPaginateTokens(t *testing.T) {
	tests := []struct {
		name     string
		tokens   []string
		pageSize uint32
		want     [][]string
	}{
		{
			name:     "2 tokens / 5 page size",
			tokens:   []string{"x", "y"},
			pageSize: 5,
			want: [][]string{
				{"x", "y"},
			},
		},
		{
			name:     "6 tokens / 5 page size",
			tokens:   []string{"x", "y", "z", "v", "q", "w"},
			pageSize: 5,
			want: [][]string{
				{"x", "y", "z", "v", "q"},
				{"w"},
			},
		},
		{
			name: "21 tokens / 5 page size",
			tokens: []string{
				"x", "y", "z", "v", "q", "w", "x", "y", "z", "v", "q", "w",
				"x", "y", "z", "v", "q", "w", "q", "w", "e",
			},
			pageSize: 5,
			want: [][]string{
				{"x", "y", "z", "v", "q"},
				{"w", "x", "y", "z", "v"},
				{"q", "w", "x", "y", "z"},
				{"v", "q", "w", "q", "w"},
				{"e"},
			},
		},
		{
			name:     "2 tokens / 4 page size",
			tokens:   []string{"x", "y"},
			pageSize: 4,
			want: [][]string{
				{"x", "y"},
			},
		},
		{
			name:     "5 tokens / 4 page size",
			tokens:   []string{"x", "y", "z", "v", "q"},
			pageSize: 4,
			want: [][]string{
				{"x", "y", "z", "v"},
				{"q"},
			},
		},
		{
			name:     "9 tokens / 4 page size",
			tokens:   []string{"x", "y", "z", "v", "q", "x", "y", "z", "v"},
			pageSize: 4,
			want: [][]string{
				{"x", "y", "z", "v"},
				{"q", "x", "y", "z"},
				{"v"},
			},
		},
		{
			name:     "2 tokens / 3 page size",
			tokens:   []string{"x", "y"},
			pageSize: 3,
			want: [][]string{
				{"x", "y"},
			},
		},
		{
			name:     "7 tokens / 3 page size",
			tokens:   []string{"x", "y", "z", "v", "q", "w", "e"},
			pageSize: 3,
			want: [][]string{
				{"x", "y", "z"},
				{"v", "q", "w"},
				{"e"},
			},
		},
		{
			name:     "0 tokens / 2 page size",
			tokens:   []string{},
			pageSize: 2,
			want:     [][]string{},
		},
		{
			name:     "1 tokens / 2 page size",
			tokens:   []string{"x"},
			pageSize: 2,
			want: [][]string{
				{"x"},
			},
		},
		{
			name:     "10 tokens / 2 page size",
			tokens:   []string{"x", "y", "z", "v", "q", "w", "x", "y", "z", "v"},
			pageSize: 2,
			want: [][]string{
				{"x", "y"}, {"z", "v"}, {"q", "w"}, {"x", "y"}, {"z", "v"},
			},
		},
		{
			name:     "0 tokens / 1 page size",
			tokens:   []string{},
			pageSize: 1,
			want:     [][]string{},
		},
		{
			name:     "1 tokens / 1 page size",
			tokens:   []string{"x"},
			pageSize: 1,
			want: [][]string{
				{"x"},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := paginateTokens(tt.tokens, tt.pageSize); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("paginateTokens() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestFetchTicketVoteResultsNilVoteDetails(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()

	pc, err := piclient.New(srv.URL, piclient.Opts{})
	if err != nil {
		t.Fatalf("piclient.New error: %v", err)
	}
	db := &ProposalsDB{client: pc}
	if _, err := db.fetchTicketVoteResults("deadbeef"); err == nil {
		t.Fatal("expected error when TicketVoteDetails returns nil Vote, got nil")
	}
}

func TestNewProposalsDBClosesDBOnInitError(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "proposals.db")
	// Use an invalid URL so piclient.New fails after bolt.Open has already
	// acquired the exclusive BoltDB file lock.
	if _, err := NewProposalsDB("://bad-url", dbPath); err == nil {
		t.Fatal("expected error from invalid Politeia URL, got nil")
	}

	reopened := make(chan error, 1)
	go func() {
		sdb, err := bolt.Open(dbPath, 0600, &bolt.Options{Timeout: 250 * time.Millisecond})
		if err == nil {
			_ = sdb.Close()
		}
		reopened <- err
	}()

	select {
	case err := <-reopened:
		if err != nil {
			t.Fatalf("reopening proposals DB after failed init returned error: %v", err)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("timed out reopening proposals DB: NewProposalsDB leaked BoltDB lock on init error")
	}
}

func TestFetchVettedTokensInventoryLimits(t *testing.T) {
	// Test repeated page detection when upstream ignores the page parameter.
	repeated := make([]string, recordsv1.InventoryPageSize)
	for i := range repeated {
		repeated[i] = fmt.Sprintf("tok-%04d", i)
	}
	payload, err := json.Marshal(recordsv1.InventoryOrderedReply{Tokens: repeated})
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(payload)
	}))
	defer srv.Close()

	pc, err := piclient.New(srv.URL, piclient.Opts{})
	if err != nil {
		t.Fatalf("piclient.New: %v", err)
	}
	db := &ProposalsDB{client: pc}
	if _, err := db.fetchVettedTokensInventory(); err == nil {
		t.Fatal("expected error when inventory repeats identical pages, got nil")
	}

	// Test total token cap when a response exceeds maxVettedInventoryTokens.
	oversized := make([]string, maxVettedInventoryTokens+1)
	for i := range oversized {
		oversized[i] = "t"
	}
	bigPayload, err := json.Marshal(recordsv1.InventoryOrderedReply{Tokens: oversized})
	if err != nil {
		t.Fatalf("json.Marshal oversized: %v", err)
	}
	bigSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(bigPayload)
	}))
	defer bigSrv.Close()

	pc2, err := piclient.New(bigSrv.URL, piclient.Opts{})
	if err != nil {
		t.Fatalf("piclient.New (oversized): %v", err)
	}
	db2 := &ProposalsDB{client: pc2}
	if _, err := db2.fetchVettedTokensInventory(); err == nil {
		t.Fatal("expected error when inventory exceeds maxVettedInventoryTokens, got nil")
	}
}

func TestProposalRecordIndexesAndUpsert(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "proposals.db")
	db, err := NewProposalsDB("https://proposals.decred.org", dbPath)
	if err != nil {
		t.Fatalf("NewProposalsDB: %v", err)
	}
	defer func() { _ = db.Close() }()

	if _, err := db.ProposalByToken("missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("ProposalByToken on empty DB = %v, want ErrNotFound", err)
	}

	chart := &pitypes.ProposalChartData{
		Yes:  []uint64{10, 20},
		No:   []uint64{1, 2},
		Time: []int64{1000, 2000},
	}
	initial := []*pitypes.ProposalRecord{
		{
			Token:      "tok-approved",
			Name:       "Proposal One",
			Timestamp:  100,
			VoteStatus: ticketvotev1.VoteStatusApproved,
			Synced:     true,
			ChartData:  chart,
		},
		{
			Token:      "tok-started",
			Name:       "Proposal Two",
			Timestamp:  200,
			VoteStatus: ticketvotev1.VoteStatusStarted,
			Synced:     false,
		},
	}
	if err := db.proposalsSave(initial); err != nil {
		t.Fatalf("proposalsSave initial: %v", err)
	}

	got, err := db.ProposalByToken("tok-approved")
	if err != nil {
		t.Fatalf("ProposalByToken: %v", err)
	}
	if got.Name != "Proposal One" {
		t.Fatalf("ProposalByToken Name = %q, want %q", got.Name, "Proposal One")
	}
	if !reflect.DeepEqual(got.ChartData, chart) {
		t.Fatalf("ProposalByToken ChartData = %+v, want %+v", got.ChartData, chart)
	}

	filtered, count, err := db.ProposalsAll(0, 10, int(ticketvotev1.VoteStatusApproved))
	if err != nil {
		t.Fatalf("ProposalsAll filtered: %v", err)
	}
	if count != 1 || len(filtered) != 1 || filtered[0].Token != "tok-approved" {
		t.Fatalf("ProposalsAll filtered = (%d, %+v), want 1 approved proposal", count, filtered)
	}
	if filtered[0].ChartData != nil {
		t.Fatalf("ProposalsAll should not load ChartData into listing records, got %+v", filtered[0].ChartData)
	}

	// Saving a record with an existing unique Token must update in place.
	updated := []*pitypes.ProposalRecord{
		{
			Token:      "tok-approved",
			Name:       "Proposal One Updated",
			Timestamp:  100,
			VoteStatus: ticketvotev1.VoteStatusApproved,
			Synced:     true,
		},
	}
	if err := db.proposalsSave(updated); err != nil {
		t.Fatalf("proposalsSave upsert: %v", err)
	}

	got, err = db.ProposalByToken("tok-approved")
	if err != nil {
		t.Fatalf("ProposalByToken after upsert: %v", err)
	}
	if got.Name != "Proposal One Updated" {
		t.Fatalf("ProposalByToken after upsert Name = %q, want %q", got.Name, "Proposal One Updated")
	}
	_, total, err := db.ProposalsAll(0, 10)
	if err != nil {
		t.Fatalf("ProposalsAll after upsert: %v", err)
	}
	if total != 2 {
		t.Fatalf("ProposalsAll total after upsert = %d, want 2", total)
	}
}
