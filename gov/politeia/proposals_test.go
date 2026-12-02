package politeia

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/asdine/storm/v3"
	recordsv1 "github.com/decred/politeia/politeiawww/api/records/v1"
	piclient "github.com/decred/politeia/politeiawww/client"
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
	// Pre-seed an incompatible type for the version key so db.Get fails after
	// storm.Open has already acquired the exclusive BoltDB file lock.
	seedDB, err := storm.Open(dbPath)
	if err != nil {
		t.Fatalf("storm.Open seed DB: %v", err)
	}
	if err := seedDB.Set(dbinfo, "version", 12345); err != nil {
		_ = seedDB.Close()
		t.Fatalf("seedDB.Set: %v", err)
	}
	if err := seedDB.Close(); err != nil {
		t.Fatalf("seedDB.Close: %v", err)
	}

	if _, err := NewProposalsDB("https://proposals.decred.org", dbPath); err == nil {
		t.Fatal("expected error when reading corrupted version entry, got nil")
	}

	reopened := make(chan error, 1)
	go func() {
		sdb, err := storm.Open(dbPath)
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
