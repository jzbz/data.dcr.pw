package rpcutils

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/decred/dcrd/chaincfg/chainhash"
	chainjson "github.com/decred/dcrd/rpc/jsonrpc/types/v4"
	"github.com/decred/dcrd/wire"
)

type stubBlockFetcher struct {
	mu      sync.Mutex
	headers map[chainhash.Hash]*chainjson.GetBlockHeaderVerboseResult
	blockCh chan struct{} // optional gate to simulate slow fetcher RPC
}

func (s *stubBlockFetcher) GetBestBlock(context.Context) (*chainhash.Hash, int64, error) {
	return &chainhash.Hash{}, 0, nil
}
func (s *stubBlockFetcher) GetBlockHash(context.Context, int64) (*chainhash.Hash, error) {
	return &chainhash.Hash{}, nil
}
func (s *stubBlockFetcher) GetBlock(ctx context.Context, hash *chainhash.Hash) (*wire.MsgBlock, error) {
	if s.blockCh != nil {
		select {
		case <-s.blockCh:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return &wire.MsgBlock{}, nil
}
func (s *stubBlockFetcher) GetBlockHeaderVerbose(_ context.Context, hash *chainhash.Hash) (*chainjson.GetBlockHeaderVerboseResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if hdr, ok := s.headers[*hash]; ok {
		return hdr, nil
	}
	return &chainjson.GetBlockHeaderVerboseResult{Hash: hash.String()}, nil
}

func TestBlockPrefetchClientNoDeadlockOrHitsRace(t *testing.T) {
	hashes := make([]chainhash.Hash, 20)
	headers := make(map[chainhash.Hash]*chainjson.GetBlockHeaderVerboseResult, len(hashes))
	for i := range hashes {
		hashes[i][0] = byte(i + 1)
	}
	for i := range hashes {
		nextStr := ""
		if i+1 < len(hashes) {
			nextStr = hashes[i+1].String()
		}
		headers[hashes[i]] = &chainjson.GetBlockHeaderVerboseResult{
			Hash:     hashes[i].String(),
			NextHash: nextStr,
			Height:   uint32(i + 1),
		}
	}

	stub := &stubBlockFetcher{headers: headers}
	p := NewBlockPrefetchClient(stub)
	defer p.Stop()

	// 1. Trigger deterministic p.hits++ data race on the p.next hit path
	// against concurrent p.Hits() calls.
	stopHits := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stopHits:
				return
			default:
				_ = p.Hits()
			}
		}
	}()

	ctx := context.Background()
	for i := 0; i < 15; i++ {
		// Seed p.next so GetBlockData takes the p.next hit branch.
		p.Lock()
		p.next = &blockData{
			hash:         hashes[i],
			msgBlock:     &wire.MsgBlock{},
			headerResult: headers[hashes[i]],
		}
		p.Unlock()
		if _, _, err := p.GetBlockData(ctx, &hashes[i]); err != nil {
			t.Fatalf("GetBlockData(%d) error: %v", i, err)
		}
	}
	close(stopHits)
	wg.Wait()

	// 2. Deterministically fill retargetChan while holding p.Lock (simulating
	// fetcher blocked waiting on p.Lock) and verify retarget does not deadlock.
	p.Lock()
	for len(p.retargetChan) < cap(p.retargetChan) {
		p.retargetChan <- &hashes[0]
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		p.retarget(hashes[19].String())
	}()
	select {
	case <-done:
	case <-time.After(300 * time.Millisecond):
		p.Unlock()
		t.Fatal("retarget deadlocked while p.Mutex was held and retargetChan was full")
	}
	p.Unlock()
}
