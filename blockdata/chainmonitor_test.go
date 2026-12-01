package blockdata

import (
	"context"
	"errors"
	"testing"

	"github.com/decred/dcrd/chaincfg/chainhash"
	"github.com/decred/dcrd/chaincfg/v3"
	"github.com/decred/dcrd/dcrutil/v4"
	chainjson "github.com/decred/dcrd/rpc/jsonrpc/types/v4"
	"github.com/decred/dcrd/wire"

	"github.com/decred/dcrdata/v8/stakedb"
	"github.com/decred/dcrdata/v8/txhelpers"
)

type stubNodeClient struct {
	getBlockErr  error
	block        *wire.MsgBlock
	header       *chainjson.GetBlockHeaderVerboseResult
	chainInfo    *chainjson.GetBlockChainInfoResult
	chainInfoErr error
	connCountErr error
	stakeDiff    *chainjson.GetStakeDifficultyResult
	estStakeDiff *chainjson.EstimateStakeDiffResult
	blockSubsidy *chainjson.GetBlockSubsidyResult
	coinSupply   dcrutil.Amount
	blockCount   int64
}

func (s *stubNodeClient) GetBlockCount(context.Context) (int64, error) { return s.blockCount, nil }
func (s *stubNodeClient) GetBlock(context.Context, *chainhash.Hash) (*wire.MsgBlock, error) {
	if s.getBlockErr != nil {
		return nil, s.getBlockErr
	}
	return s.block, nil
}
func (s *stubNodeClient) GetBlockHeaderVerbose(context.Context, *chainhash.Hash) (*chainjson.GetBlockHeaderVerboseResult, error) {
	return s.header, nil
}
func (s *stubNodeClient) GetCoinSupply(context.Context) (dcrutil.Amount, error) {
	return s.coinSupply, nil
}
func (s *stubNodeClient) GetBlockSubsidy(context.Context, int64, uint16) (*chainjson.GetBlockSubsidyResult, error) {
	return s.blockSubsidy, nil
}
func (s *stubNodeClient) GetBlockChainInfo(context.Context) (*chainjson.GetBlockChainInfoResult, error) {
	return s.chainInfo, s.chainInfoErr
}
func (s *stubNodeClient) GetConnectionCount(context.Context) (int64, error) { return 0, s.connCountErr }
func (s *stubNodeClient) EstimateStakeDiff(context.Context, *uint32) (*chainjson.EstimateStakeDiffResult, error) {
	return s.estStakeDiff, nil
}
func (s *stubNodeClient) GetStakeDifficulty(context.Context) (*chainjson.GetStakeDifficultyResult, error) {
	return s.stakeDiff, nil
}

func TestReorgHandlerCollectErrorDoesNotPanicNilWG(t *testing.T) {
	collector := NewCollector(&stubNodeClient{getBlockErr: errors.New("rpc unavailable")}, chaincfg.MainNetParams(), nil)
	cm := NewChainMonitor(context.Background(), collector, nil, nil)

	err := cm.ReorgHandler(&txhelpers.ReorgData{
		NewChainHead:   chainhash.Hash{1},
		NewChainHeight: 100,
	})
	if err == nil {
		t.Fatal("expected error from ReorgHandler on collect failure, got nil")
	}
}

func TestCollectorNilChainInfoAndNonFatalConnCount(t *testing.T) {
	params := chaincfg.MainNetParams()
	sdb, _, err := stakedb.NewStakeDatabase(nil, params, t.TempDir())
	if err != nil {
		t.Fatalf("NewStakeDatabase error: %v", err)
	}
	defer sdb.Close()

	blk := params.GenesisBlock
	blkHash := params.GenesisHash
	hdr := &chainjson.GetBlockHeaderVerboseResult{
		Hash:   blkHash.String(),
		Height: 0,
	}

	// 1. CollectHash when GetBlockChainInfo fails must not panic on nil chainInfo
	// and must not leak the non-fatal warning error as a return error.
	stub1 := &stubNodeClient{
		block:        blk,
		header:       hdr,
		blockSubsidy: &chainjson.GetBlockSubsidyResult{PoW: 1, PoS: 1, Developer: 1, Total: 3},
		chainInfo:    nil,
		chainInfoErr: errors.New("temporary chaininfo failure"),
	}
	col1 := NewCollector(stub1, params, sdb)
	bd, _, err := col1.CollectHash(&blkHash)
	if err != nil {
		t.Fatalf("CollectHash returned non-fatal GetBlockChainInfo error: %v", err)
	}
	if bd == nil || bd.BlockchainInfo != nil {
		t.Fatalf("expected non-nil BlockData with nil BlockchainInfo, got %+v", bd)
	}

	// 2. Collect when GetConnectionCount fails must log warning and return nil error.
	stub2 := &stubNodeClient{
		block:        blk,
		header:       hdr,
		blockSubsidy: &chainjson.GetBlockSubsidyResult{PoW: 1, PoS: 1, Developer: 1, Total: 3},
		chainInfo:    &chainjson.GetBlockChainInfoResult{BestBlockHash: blkHash.String()},
		stakeDiff:    &chainjson.GetStakeDifficultyResult{CurrentStakeDifficulty: 10},
		estStakeDiff: &chainjson.EstimateStakeDiffResult{},
		connCountErr: errors.New("temporary getconnectioncount failure"),
	}
	col2 := NewCollector(stub2, params, sdb)
	bd2, _, err := col2.Collect()
	if err != nil {
		t.Fatalf("Collect returned non-fatal GetConnectionCount error: %v", err)
	}
	if bd2 == nil {
		t.Fatal("expected non-nil BlockData from Collect")
	}
}
