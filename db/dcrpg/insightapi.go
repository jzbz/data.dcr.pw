// Copyright (c) 2018-2021, The Decred developers
// Copyright (c) 2017, The dcrdata developers
// See LICENSE for details.

package dcrpg

import (
	"context"
	"encoding/hex"
	"sort"
	"time"

	"github.com/decred/dcrd/chaincfg/chainhash"
	chainjson "github.com/decred/dcrd/rpc/jsonrpc/types/v4"
	"github.com/decred/dcrd/rpcclient/v8"
	"github.com/decred/dcrd/txscript/v4/stdaddr"
	"github.com/decred/dcrd/wire"

	apitypes "github.com/decred/dcrdata/v8/api/types"
	"github.com/decred/dcrdata/v8/db/cache"
	"github.com/decred/dcrdata/v8/db/dbtypes"
	"github.com/decred/dcrdata/v8/txhelpers"
)

// GetTransactionByHash gets a wire.MsgTx for the specified transaction hash.
func (pgb *ChainDB) GetTransactionByHash(ctx context.Context, txid string) (*wire.MsgTx, error) {
	txhash, err := chainhash.NewHashFromStr(txid)
	if err != nil {
		return nil, err
	}
	tx, err := pgb.Client.GetRawTransaction(ctx, txhash)
	if err != nil {
		return nil, err
	}
	return tx.MsgTx(), nil
}

// GetRawTransactionVerbose gets a chainjson.TxRawResult for the specified
// transaction hash.
func (pgb *ChainDB) GetRawTransactionVerbose(ctx context.Context, txid *chainhash.Hash) (*chainjson.TxRawResult, error) {
	txraw, err := pgb.Client.GetRawTransactionVerbose(ctx, txid)
	if err != nil {
		log.Errorf("GetRawTransactionVerbose failed for: %s", txid)
		return nil, err
	}
	return txraw, nil
}

// SendRawTransaction attempts to decode the input serialized transaction,
// passed as hex encoded string, and broadcast it, returning the tx hash.
func (pgb *ChainDB) SendRawTransaction(ctx context.Context, txhex string) (string, error) {
	msg, err := txhelpers.MsgTxFromHex(txhex)
	if err != nil {
		log.Errorf("SendRawTransaction failed: could not decode hex")
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	hash, err := pgb.Client.SendRawTransaction(ctx, msg, true)
	if err != nil {
		log.Errorf("SendRawTransaction failed: %v", err)
		return "", err
	}
	return hash.String(), err
}

// InsightAddressTransactions performs DB queries to get all transaction hashes
// for the specified addresses in descending order by time, then ascending order
// by hash. It also returns a list of recently (defined as greater than
// recentBlockHeight) confirmed transactions that can be used to validate
// mempool status.
func (pgb *ChainDB) InsightAddressTransactions(ctx context.Context, addr []string, recentBlockHeight int64) (txs, recentTxs []chainhash.Hash, err error) {
	// Time of a "recent" block
	recentBlocktime, err0 := pgb.BlockTimeByHeight(ctx, recentBlockHeight)
	if err0 != nil {
		return nil, nil, err0
	}

	// Retrieve all merged address rows for these addresses.
	rowsPerAddr := make([][]*dbtypes.AddressRowMerged, 0, len(addr))
	for i := range addr {
		rows, err := pgb.AddressRowsMerged(ctx, addr[i])
		if err != nil {
			return nil, nil, err
		}
		rowsPerAddr = append(rowsPerAddr, rows)
	}

	txs, recentTxs = mergeAddressTxns(rowsPerAddr, recentBlocktime)
	return
}

// mergeAddressTxns combines the merged address rows of one or more addresses
// into a single list of transaction hashes, newest first, listing a
// transaction that involves more than one of the addresses only once. Each
// address's rows are expected newest first; transactions with the same block
// time keep that order, with earlier addresses first. recentTxs lists the
// transactions with a block time after recentBlocktime, in the same order.
func mergeAddressTxns(rowsPerAddr [][]*dbtypes.AddressRowMerged, recentBlocktime int64) (txs, recentTxs []chainhash.Hash) {
	var merged []*dbtypes.AddressRowMerged
	if len(rowsPerAddr) == 1 {
		merged = rowsPerAddr[0]
	} else {
		seen := make(map[dbtypes.ChainHash]struct{})
		for _, rows := range rowsPerAddr {
			for _, r := range rows {
				if _, ok := seen[r.TxHash]; ok {
					continue
				}
				seen[r.TxHash] = struct{}{}
				merged = append(merged, r)
			}
		}
		sort.SliceStable(merged, func(i, j int) bool {
			return merged[i].TxBlockTime > merged[j].TxBlockTime
		})
	}

	txs = make([]chainhash.Hash, 0, len(merged))
	for _, r := range merged {
		txs = append(txs, chainhash.Hash(r.TxHash))
		if r.TxBlockTime > recentBlocktime {
			recentTxs = append(recentTxs, chainhash.Hash(r.TxHash))
		}
	}
	return
}

// OutpointAddresses fetches all addresses and the value of a given outpoint
// (txHash:voutIndex).
func (pgb *ChainDB) OutpointAddresses(ctx context.Context, txHash string, voutIndex uint32) ([]string, int64, error) {
	ch, err := chainHashFromStr(txHash)
	if err != nil {
		return nil, 0, err
	}
	ctx, cancel := context.WithTimeout(ctx, pgb.queryTimeout)
	defer cancel()
	_, addrs, val, err := retrieveAddressIDsByOutpoint(ctx, pgb.db, ch, voutIndex)
	return addrs, val, pgb.replaceCancelError(err)
}

// GetTransactionHex returns the full serialized transaction for the specified
// transaction hash as a hex encode string.
func (pgb *ChainDB) GetTransactionHex(ctx context.Context, txid *chainhash.Hash) string {
	tx, err := pgb.Client.GetRawTransaction(ctx, txid)
	if err != nil {
		log.Errorf("GetRawTransaction(%v) failed: %v", txid, err)
		return ""
	}
	txHex, err := txhelpers.MsgTxToHex(tx.MsgTx())
	if err != nil {
		log.Errorf("MsgTxToHex for tx %v: %v", txid, err)
		return ""
	}
	return txHex
}

// GetBlockVerboseByHash returns a *chainjson.GetBlockVerboseResult for the
// specified block hash, optionally with transaction details.
func (pgb *ChainDB) GetBlockVerboseByHash(ctx context.Context, hash string, verboseTx bool) *chainjson.GetBlockVerboseResult {
	blockhash, err := chainhash.NewHashFromStr(hash)
	if err != nil {
		log.Errorf("Invalid block hash %s", hash)
		return nil
	}

	blockVerbose, err := pgb.Client.GetBlockVerbose(ctx, blockhash, verboseTx)
	if err != nil {
		log.Errorf("GetBlockVerbose(%v) failed: %v", hash, err)
		return nil
	}
	return blockVerbose
}

// GetTransactionsForBlockByHash returns a *apitypes.BlockTransactions for the
// block with the specified hash.
func (pgb *ChainDB) GetTransactionsForBlockByHash(ctx context.Context, hash string) *apitypes.BlockTransactions {
	blockVerbose := pgb.GetBlockVerboseByHash(ctx, hash, false)
	return makeBlockTransactions(blockVerbose)
}

func makeBlockTransactions(blockVerbose *chainjson.GetBlockVerboseResult) *apitypes.BlockTransactions {
	if blockVerbose == nil {
		return nil
	}

	blockTransactions := new(apitypes.BlockTransactions)

	blockTransactions.Tx = make([]string, len(blockVerbose.Tx))
	copy(blockTransactions.Tx, blockVerbose.Tx)

	blockTransactions.STx = make([]string, len(blockVerbose.STx))
	copy(blockTransactions.STx, blockVerbose.STx)

	return blockTransactions
}

// GetBlockHash returns the hash of the block at the specified height. TODO:
// create GetBlockHashes to return all blocks at a given height.
func (pgb *ChainDB) GetBlockHash(ctx context.Context, idx int64) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, pgb.queryTimeout)
	defer cancel()
	hash, err := retrieveBlockHash(ctx, pgb.db, idx)
	if err != nil {
		log.Errorf("Unable to get block hash for block number %d: %v", idx, err)
		return "", pgb.replaceCancelError(err)
	}
	return hash.String(), nil
}

// BlockSummaryTimeRange returns the blocks created within a specified time
// range (min, max time), up to limit transactions.
func (pgb *ChainDB) BlockSummaryTimeRange(ctx context.Context, min, max int64, limit int) ([]dbtypes.BlockDataBasic, error) {
	ctx, cancel := context.WithTimeout(ctx, pgb.queryTimeout)
	defer cancel()
	blockSummary, err := retrieveBlockSummaryByTimeRange(ctx, pgb.db, min, max, limit)
	return blockSummary, pgb.replaceCancelError(err)
}

// AddressUTXO returns the unspent transaction outputs (UTXOs) paying to the
// specified address in a []*dbtypes.AddressTxnOutput.
func (pgb *ChainDB) AddressUTXO(ctx context.Context, address string) ([]*dbtypes.AddressTxnOutput, bool, error) {
	_, err := stdaddr.DecodeAddress(address, pgb.chainParams)
	if err != nil {
		return nil, false, err
	}

	// Check the cache first.
	bestHash, height := pgb.BestBlock()
	utxos, validHeight := pgb.AddressCache.UTXOs(address)
	if utxos != nil && validHeight != nil /* validHeight.Hash == *bestHash */ {
		return utxos, false, nil
	}

	// Cache is empty or stale.

	// Make the pointed to AddressTxnOutput structs eligible for garbage
	// collection. pgb.AddressCache.StoreUTXOs sets a new slice retrieved from
	// the database, so we do not want to hang on to a copy of the old slice.
	var oldUTXOs bool
	if utxos != nil {
		//nolint:ineffassign
		utxos = nil
		oldUTXOs = true // flag to clear them from cache if we update them
	}

	busy, wait, done := pgb.CacheLocks.utxo.TryLock(address)
	if busy {
		// Let others get the wait channel while we wait.
		// To return stale cache data if it is available:
		// utxos, _ := pgb.AddressCache.UTXOs(address)
		// if utxos != nil {
		// 	return utxos, nil
		// }
		<-wait

		// Try again, starting with the cache.
		return pgb.AddressUTXO(ctx, address)
	}

	// We will run the DB query, so block others from doing the same. When query
	// and/or cache update is completed, broadcast to any waiters that the coast
	// is clear.
	defer done()

	// Prior to performing the query, clear the old UTXOs to save memory.
	if oldUTXOs {
		pgb.AddressCache.ClearUTXOs(address)
	}

	// Query the DB for the current UTXO set for this address.
	ctx, cancel := context.WithTimeout(ctx, pgb.queryTimeout)
	defer cancel()
	txnOutputs, err := retrieveAddressDbUTXOs(ctx, pgb.db, address)
	if err != nil {
		return nil, false, pgb.replaceCancelError(err)
	}
	// Get the pkscripts that db doesn't have. The requests are pipelined in
	// batches to avoid a full node round trip per output while bounding the
	// number of requests outstanding at once.
	const maxPendingTxOuts = 64
	futures := make([]*rpcclient.FutureGetTxOutResult, 0, min(len(txnOutputs), maxPendingTxOuts))
	for start := 0; start < len(txnOutputs); start += maxPendingTxOuts {
		batch := txnOutputs[start:min(start+maxPendingTxOuts, len(txnOutputs))]
		futures = futures[:0]
		for _, out := range batch {
			futures = append(futures, pgb.Client.GetTxOutAsync(ctx,
				(*chainhash.Hash)(&out.TxHash), out.Vout, out.Tree, false))
		}
		for i, out := range batch {
			txOutRes, err := futures[i].Receive()
			if err != nil {
				log.Warnf("could not get tx out (%v:%d): %v", out.TxHash, out.Vout, err)
				continue
			}
			if txOutRes == nil {
				// Spent or unknown to the node, e.g. spent in a block not
				// yet processed by the DB.
				log.Debugf("tx out (%v:%d) not found in the node's UTXO set", out.TxHash, out.Vout)
				continue
			}

			out.PkScript, _ = hex.DecodeString(txOutRes.ScriptPubKey.Hex)
		}
	}

	// Update the address cache only if the best block has not changed while
	// the DB query and node lookups were in flight.
	var cacheUpdated bool
	if pgb.isBestBlock(bestHash, height) {
		cacheUpdated = pgb.AddressCache.StoreUTXOs(address, txnOutputs,
			cache.NewBlockID(bestHash, height))
	}
	return txnOutputs, cacheUpdated, nil
}

// SpendDetailsForFundingTx will return the details of any spending transactions
// (tx, index, block height) for a given funding transaction.
func (pgb *ChainDB) SpendDetailsForFundingTx(ctx context.Context, fundHash string) ([]*apitypes.SpendByFundingHash, error) {
	ch, err := chainHashFromStr(fundHash)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, pgb.queryTimeout)
	defer cancel()
	addrRow, err := retrieveSpendingTxsByFundingTxWithBlockHeight(ctx, pgb.db, ch)
	if err != nil {
		return nil, pgb.replaceCancelError(err)
	}
	return addrRow, nil
}
