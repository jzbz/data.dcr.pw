package main

import (
	"context"
	"errors"
	"testing"

	"github.com/decred/dcrd/chaincfg/chainhash"
	"github.com/decred/dcrd/chaincfg/v3"
	"github.com/decred/dcrd/dcrutil/v4"
	"github.com/decred/dcrd/wire"
	"github.com/decred/dcrdata/v8/stakedb"
	"github.com/decred/dcrdata/v8/txhelpers"
	"github.com/decred/slog"
)

type stubStakeNodeClient struct {
	genesis *wire.MsgBlock
}

func (c *stubStakeNodeClient) GetRawTransaction(context.Context, *chainhash.Hash) (*dcrutil.Tx, error) {
	return nil, errors.New("not implemented")
}

func (c *stubStakeNodeClient) GetRawTransactionPromise(context.Context, *chainhash.Hash) txhelpers.TxReceiver {
	return nil
}

func (c *stubStakeNodeClient) GetBlockHash(_ context.Context, blockHeight int64) (*chainhash.Hash, error) {
	if blockHeight == 0 {
		h := c.genesis.BlockHash()
		return &h, nil
	}
	return nil, errors.New("not found")
}

func (c *stubStakeNodeClient) GetBlock(_ context.Context, blockHash *chainhash.Hash) (*wire.MsgBlock, error) {
	if blockHash != nil && *blockHash == c.genesis.BlockHash() {
		return c.genesis, nil
	}
	return nil, errors.New("not found")
}

func (c *stubStakeNodeClient) GetBlockHeader(_ context.Context, hash *chainhash.Hash) (*wire.BlockHeader, error) {
	if hash != nil && *hash == c.genesis.BlockHash() {
		h := c.genesis.Header
		return &h, nil
	}
	return nil, errors.New("not found")
}

// TestStakeDatabaseReopenEmptyNewTickets guards against goleveldb versions
// (such as v1.0.1-0.20220721030215-126854af5e6d) where memdb Get returns nil
// instead of a non-nil empty slice for zero-length values. dcrd's ffldb and
// stake/v5 rely on []byte{} != nil when storing empty new-ticket lists (e.g.
// genesis or any block with zero maturing tickets).
func TestStakeDatabaseReopenEmptyNewTickets(t *testing.T) {
	stakedb.UseLogger(slog.Disabled)

	params := chaincfg.MainNetParams()
	client := &stubStakeNodeClient{genesis: params.GenesisBlock}
	dir := t.TempDir()

	sdb, _, err := stakedb.NewStakeDatabase(client, params, dir)
	if err != nil {
		t.Fatalf("initial NewStakeDatabase failed: %v", err)
	}
	if err := sdb.Close(); err != nil {
		t.Fatalf("initial Close failed: %v", err)
	}

	sdb2, height, err := stakedb.NewStakeDatabase(client, params, dir)
	if err != nil {
		t.Fatalf("reopen NewStakeDatabase failed: %v", err)
	}
	defer sdb2.Close()

	if height != 0 {
		t.Fatalf("reopened height = %d, want 0", height)
	}
}
