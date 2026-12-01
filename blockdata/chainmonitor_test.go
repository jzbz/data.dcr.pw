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
