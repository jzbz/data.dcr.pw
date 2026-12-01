package stakedb

import (
	"testing"

	"github.com/decred/dcrd/chaincfg/chainhash"
	"github.com/decred/dcrd/chaincfg/v3"
	"github.com/decred/dcrdata/v8/txhelpers"
)

func TestReorgHandlerNilTipHashDoesNotPanic(t *testing.T) {
	cm := &ChainMonitor{}
	err := cm.ReorgHandler(&txhelpers.ReorgData{
		NewChainHead:   chainhash.Hash{1},
		NewChainHeight: 10,
		NewChain:       nil, // triggers switchToSideChain error with nil stakeDBTipHash
	})
	if err == nil {
		t.Fatal("expected error from ReorgHandler with empty NewChain, got nil")
	}

	// Ensure mutex was unlocked properly via defer.
	if !cm.mtx.TryLock() {
		t.Fatal("ChainMonitor mutex remained locked after ReorgHandler error")
	}
	cm.mtx.Unlock()
}

func TestPoolInfoBestPoolValueRace(t *testing.T) {
	params := chaincfg.MainNetParams()
	sdb, _, err := NewStakeDatabase(nil, params, t.TempDir())
	if err != nil {
		t.Fatalf("NewStakeDatabase error: %v", err)
	}
	defer sdb.Close()

	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 100; i++ {
			sdb.liveTicketMtx.Lock()
			sdb.poolValue += 100
			sdb.liveTicketMtx.Unlock()
		}
	}()
	for i := 0; i < 100; i++ {
		_ = sdb.PoolInfoBest()
	}
	<-done
}
