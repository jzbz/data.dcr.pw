// Copyright (c) 2018-2021, The Decred developers
// Copyright (c) 2017, Jonathan Chappelow
// See LICENSE for details.

package mempool

import (
	"context"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/decred/dcrd/blockchain/stake/v5"
	"github.com/decred/dcrd/chaincfg/chainhash"
	"github.com/decred/dcrd/chaincfg/v3"
	chainjson "github.com/decred/dcrd/rpc/jsonrpc/types/v4"
	"github.com/decred/dcrd/wire"

	exptypes "github.com/decred/dcrdata/v8/explorer/types"
	pstypes "github.com/decred/dcrdata/v8/pubsub/types"
	"github.com/decred/dcrdata/v8/txhelpers"
)

// MempoolDataSaver is an interface for storing mempool data.
type MempoolDataSaver interface {
	StoreMPData(*StakeData, []exptypes.MempoolTx, *exptypes.MempoolInfo)
}

// MempoolAddressStore wraps txhelpers.MempoolAddressStore with a Mutex.
type MempoolAddressStore struct {
	mtx   sync.Mutex
	store txhelpers.MempoolAddressStore
}

// MempoolMonitor processes new transactions as they are added to mempool, and
// forwards the processed data on channels assigned during construction. An
// inventory of transactions in the current mempool is maintained to prevent
// repetitive data processing and signaling. Periodically, such as after a new
// block is mined, the mempool info and the transaction inventory are rebuilt
// fresh via the CollectAndStore method. A DataCollector is required to
// perform the collection and parsing, and an optional []MempoolDataSaver is
// used to to forward the data to arbitrary destinations. The last block's
// height, hash, and time are kept in memory in order to properly process votes
// in mempool.
type MempoolMonitor struct {
	mtx        sync.RWMutex
	collectMtx sync.Mutex
	storeMtx   sync.Mutex
	ctx        context.Context
	mpoolInfo  MempoolInfo
	inventory  *exptypes.MempoolInfo
	addrMap    MempoolAddressStore
	txnsStore  txhelpers.TxnsStore // protected by addrMap.mtx
	lastBlock  BlockID
	params     *chaincfg.Params
	collector  *DataCollector
	dataSavers []MempoolDataSaver

	// Outgoing message
	signalOuts []chan<- pstypes.HubMessage
}

// NewMempoolMonitor creates a new MempoolMonitor. The MempoolMonitor receives
// notifications of new transactions on newTxInChan, and of new blocks on the
// same channel using a nil transaction message. Once TxHandler is started, the
// MempoolMonitor will process incoming transactions, and forward new ones on
// via the newTxOutChan following an appropriate signal on hubRelay.
func NewMempoolMonitor(ctx context.Context, collector *DataCollector,
	savers []MempoolDataSaver, params *chaincfg.Params,
	signalOuts []chan<- pstypes.HubMessage, initialStore bool) (*MempoolMonitor, error) {

	// Make the skeleton MempoolMonitor.
	p := &MempoolMonitor{
		ctx:        ctx,
		params:     params,
		collector:  collector,
		dataSavers: savers,
		signalOuts: signalOuts,
	}

	if initialStore {
		return p, p.CollectAndStore()
	}
	_, _, _, err := p.Refresh()
	return p, err
}

// LastBlockHash returns the hash of the most recently stored block.
func (p *MempoolMonitor) LastBlockHash() chainhash.Hash {
	p.mtx.RLock()
	defer p.mtx.RUnlock()
	return p.lastBlock.Hash
}

// LastBlockHeight returns the height of the most recently stored block.
func (p *MempoolMonitor) LastBlockHeight() int64 {
	p.mtx.RLock()
	defer p.mtx.RUnlock()
	return p.lastBlock.Height
}

// LastBlockTime returns the time of the most recently stored block.
func (p *MempoolMonitor) LastBlockTime() int64 {
	p.mtx.RLock()
	defer p.mtx.RUnlock()
	return p.lastBlock.Time
}

// BlockHandler satisfies notification.BlockHandler. Triggers a websocket update.
func (p *MempoolMonitor) BlockHandler(height uint32, _ string) error {
	// Signal a new block
	log.Debugf("New block at height %d - starting CollectAndStore...", height)
	_ = p.CollectAndStore()
	log.Debugf("New Block at height %d - sending SigMempoolUpdate to hub relay...", height)
	// p.signalOuts <- pstypes.SigMempoolUpdate
	p.hubSend(pstypes.SigMempoolUpdate, nil, time.Second*10)
	return nil
}

// TxHandler receives signals from OnTxAccepted via the newTxIn, indicating that
// a new transaction has entered mempool. This function should be launched as a
// goroutine, and stopped by closing the quit channel, the broadcasting
// mechanism used by main. The newTxIn contains a chain hash for the transaction
// from the notification, or a zero value hash indicating it was from a Ticker
// or manually triggered.
func (p *MempoolMonitor) TxHandler(rawTx *chainjson.TxRawResult) error {
	log.Tracef("TxHandler: new transaction: %v.", rawTx.Txid)

	// Ignore this tx if it was received before the last block.
	if rawTx.Time < p.LastBlockTime() {
		log.Debugf("Old: %d < %d", rawTx.Time, p.LastBlockTime())
		return nil
	}

	msgTx, err := txhelpers.MsgTxFromHex(rawTx.Hex)
	if err != nil {
		log.Errorf("Failed to decode transaction: %v", err)
		return err
	}

	hash := msgTx.CachedTxHash().String()
	txType := txhelpers.DetermineTxType(msgTx)
	txTypeStr := txhelpers.TxTypeToString(int(txType))

	// Quick pre-check under read locks so duplicate transactions and votes for
	// future blocks return before issuing any prevout RPCs.
	p.mtx.RLock()
	p.inventory.RLock()
	var txExists bool
	if txType == stake.TxTypeRegular {
		_, txExists = p.inventory.InvRegular[hash]
	} else {
		_, txExists = p.inventory.InvStake[hash]
	}
	lastBlock := p.lastBlock
	p.inventory.RUnlock()
	p.mtx.RUnlock()

	if txExists {
		log.Tracef("Not broadcasting duplicate %s notification: %s", txTypeStr, hash)
		return nil // back to waiting for new tx signal
	}

	// If this is a vote, decode vote bits without holding any locks so
	// undecodable votes and votes for a future block do no RPC or state work.
	var voteInfo *exptypes.VoteInfo
	var voteValidationHeight int64
	if txType == stake.TxTypeSSGen {
		validation, version, bits, choices, tspendVotes, err := txhelpers.SSGenVoteChoices(msgTx, p.params)
		if err != nil {
			return fmt.Errorf("cannot get vote choices for %s: %w", hash, err)
		}

		// Votes on the next block may be received just prior to dcrdata
		// actually processing the new block. Do not broadcast these ahead of
		// the full update with the new block signal as the vote will be
		// included in that update.
		if validation.Height > lastBlock.Height {
			log.Trace("Got a vote for a future block. Waiting to pull it "+
				"out of mempool with new block signal. Vote: ", hash)
			return nil
		}

		voteValidationHeight = validation.Height
		voteInfo = &exptypes.VoteInfo{
			Validation: exptypes.BlockValidation{
				Hash:     validation.Hash.String(),
				Height:   validation.Height,
				Validity: validation.Validity,
			},
			Version:     version,
			Bits:        bits,
			Choices:     choices,
			TicketSpent: msgTx.TxIn[1].PreviousOutPoint.Hash.String(),
			TSpends:     exptypes.ConvertTSpendVotes(tspendVotes),
		}
	}

	// Fetch prevout transactions into local staging maps before taking any
	// locks so synchronous dcrd RPCs cannot stall concurrent readers or block
	// handlers.
	stagedAddrStore := make(txhelpers.MempoolAddressStore)
	stagedTxns := make(txhelpers.TxnsStore)
	var newPrevOuts int
	var valsIn []int64
	if p.collector != nil && p.collector.dcrdChainSvr != nil {
		newPrevOuts, _, valsIn = txhelpers.TxPrevOutsByAddr(
			stagedAddrStore, stagedTxns, msgTx, p.collector.dcrdChainSvr, p.params)
	} else {
		valsIn = make([]int64, len(msgTx.TxIn))
	}

	// Set the input values since they are generally not set in the msgTx for a
	// mempool transaction. This must be done before msgTx is shared via
	// txnsStore.
	for i, txini := range msgTx.TxIn {
		txini.ValueIn = valsIn[i]
	}

	fee, feeRate := txhelpers.TxFeeRate(msgTx)

	// Re-acquire locks briefly to validate against any concurrent block/tx
	// updates and commit in-memory state.
	p.mtx.RLock()      // do not allow p.inventory to be reset
	p.inventory.Lock() // do not allow *p.inventory to be accessed

	if rawTx.Time < p.lastBlock.Time {
		p.inventory.Unlock()
		p.mtx.RUnlock()
		log.Debugf("Old: %d < %d", rawTx.Time, p.lastBlock.Time)
		return nil
	}

	if txType == stake.TxTypeRegular {
		_, txExists = p.inventory.InvRegular[hash]
	} else {
		_, txExists = p.inventory.InvStake[hash]
	}
	if txExists {
		log.Tracef("Not broadcasting duplicate %s notification: %s", txTypeStr, hash)
		p.inventory.Unlock()
		p.mtx.RUnlock()
		return nil
	}

	if voteInfo != nil {
		if voteValidationHeight > p.lastBlock.Height {
			p.inventory.Unlock()
			p.mtx.RUnlock()
			log.Trace("Got a vote for a future block. Waiting to pull it "+
				"out of mempool with new block signal. Vote: ", hash)
			return nil
		}
		voteInfo.ForLastBlock = voteInfo.VotesOnBlock(p.lastBlock.Hash.String())
	}

	// Commit outpoints and staged prevouts in the addrMap and txnsStore.
	p.addrMap.mtx.Lock()
	if p.addrMap.store == nil {
		p.addrMap.store = make(txhelpers.MempoolAddressStore)
	}
	txAddresses := make(map[string]struct{})
	newOuts, addressesOut := txhelpers.TxOutpointsByAddr(p.addrMap.store, msgTx,
		p.params)
	var newOutAddrs int
	for addr, isNew := range addressesOut {
		txAddresses[addr] = struct{}{}
		if isNew {
			newOutAddrs++
		}
	}

	if p.txnsStore == nil {
		p.txnsStore = make(txhelpers.TxnsStore)
	}
	for prevHash, prevTxData := range stagedTxns {
		p.txnsStore[prevHash] = prevTxData
	}
	var newInAddrs int
	for addr, staged := range stagedAddrStore {
		txAddresses[addr] = struct{}{}
		if existing := p.addrMap.store[addr]; existing != nil {
			existing.PrevOuts = append(existing.PrevOuts, staged.PrevOuts...)
		} else {
			p.addrMap.store[addr] = staged
			newInAddrs++
		}
	}

	// Store the current mempool transaction, block info zeroed.
	p.txnsStore[*msgTx.CachedTxHash()] = &txhelpers.TxWithBlockData{
		Tx:          msgTx,
		MemPoolTime: rawTx.Time,
	}
	p.addrMap.mtx.Unlock()

	log.Tracef("New transaction (%s: %s) added %d new and %d previous outpoints, "+
		"%d out addrs (%d new), %d prev out addrs (%d new).",
		txTypeStr, hash, newOuts, newPrevOuts,
		len(addressesOut), newOutAddrs, len(stagedAddrStore), newInAddrs)

	// Iterate the state id.
	p.inventory.Ident++

	tx := exptypes.MempoolTx{
		TxID:      hash,
		Version:   rawTx.Version,
		Fees:      fee.ToCoin(),
		FeeRate:   feeRate.ToCoin(),
		VinCount:  len(msgTx.TxIn),
		VoutCount: len(msgTx.TxOut),
		Vin:       exptypes.MsgTxMempoolInputs(msgTx),
		// Coinbase is not in mempool
		Hash:     hash,
		Time:     rawTx.Time,
		Size:     int32(len(rawTx.Hex) / 2),
		TotalOut: txhelpers.TotalOutFromMsgTx(msgTx).ToCoin(),
		Type:     txTypeStr,
		TypeID:   int(txType),
		VoteInfo: voteInfo,
	}

	// Maintain a separate total that excludes votes for sidechain
	// blocks and multiple votes that spend the same ticket.
	likelyMineable := true

	// Add the tx to the appropriate tx slice in inventory and update
	// the count for the transaction type.
	switch txType {
	case stake.TxTypeRegular:
		p.inventory.InvRegular[tx.Hash] = struct{}{}
		p.inventory.Transactions = append([]exptypes.MempoolTx{tx}, p.inventory.Transactions...)
		p.inventory.NumRegular++
		p.inventory.LikelyMineable.RegularTotal += tx.TotalOut

	case stake.TxTypeSStx:
		p.inventory.InvStake[tx.Hash] = struct{}{}
		p.inventory.Tickets = append([]exptypes.MempoolTx{tx}, p.inventory.Tickets...)
		p.inventory.NumTickets++
		p.inventory.LikelyMineable.TicketTotal += tx.TotalOut

	case stake.TxTypeSSGen:
		// Future votes and votes that could not be decoded returned above.
		p.inventory.InvStake[tx.Hash] = struct{}{}
		p.inventory.Votes = append([]exptypes.MempoolTx{tx}, p.inventory.Votes...)
		//sort.Sort(byHeight(p.inventory.Votes))
		p.inventory.NumVotes++

		// Multiple transactions can be in mempool from the same ticket.
		// We need to insure we do not double count these votes.
		tx.VoteInfo.SetTicketIndex(p.inventory.TicketIndexes)
		votingInfo := &p.inventory.VotingInfo
		if tx.VoteInfo.ForLastBlock && !votingInfo.VotedTickets[tx.VoteInfo.TicketSpent] {
			votingInfo.VotedTickets[tx.VoteInfo.TicketSpent] = true
			votingInfo.TicketsVoted++
			p.inventory.LikelyMineable.VoteTotal += tx.TotalOut
			p.inventory.VotingInfo.Tally(tx.VoteInfo)
		} else {
			likelyMineable = false
		}

	case stake.TxTypeSSRtx:
		p.inventory.InvStake[tx.Hash] = struct{}{}
		p.inventory.Revocations = append([]exptypes.MempoolTx{tx}, p.inventory.Revocations...)
		p.inventory.NumRevokes++
		p.inventory.LikelyMineable.RevokeTotal += tx.TotalOut

	case stake.TxTypeTSpend:
		p.inventory.InvStake[tx.Hash] = struct{}{}
		p.inventory.TSpends = append([]exptypes.MempoolTx{tx}, p.inventory.TSpends...)
		likelyMineable = false // really depends on vote choices and TreasuryVoteInterval
		// p.inventory.LikelyMineable.TSpendTotal += tx.TotalOut

	case stake.TxTypeTAdd:
		p.inventory.InvStake[tx.Hash] = struct{}{}
		p.inventory.TAdds = append([]exptypes.MempoolTx{tx}, p.inventory.TAdds...)
		p.inventory.LikelyMineable.TAddTotal += tx.TotalOut

	case stake.TxTypeTreasuryBase:
		// treasurybase should never be in mempool so let's warn
		log.Warnf("Treasury base in mempool! %v", tx.TxID)
	}

	// Update latest transactions, popping the oldest transaction off
	// the back if necessary to limit to NumLatestMempoolTxns.
	numLatest := len(p.inventory.LatestTransactions)
	if numLatest >= NumLatestMempoolTxns {
		p.inventory.LatestTransactions = append([]exptypes.MempoolTx{tx},
			p.inventory.LatestTransactions[:numLatest-1]...)
	} else {
		p.inventory.LatestTransactions = append([]exptypes.MempoolTx{tx},
			p.inventory.LatestTransactions...)
	}

	// Store totals.
	p.inventory.NumAll++
	p.inventory.TotalOut += tx.TotalOut
	p.inventory.TotalSize += tx.Size
	if likelyMineable {
		p.inventory.LikelyMineable.Size += tx.Size
		p.inventory.LikelyMineable.FormattedSize = exptypes.BytesString(uint64(p.inventory.LikelyMineable.Size))
		p.inventory.LikelyMineable.Total += tx.TotalOut
		p.inventory.LikelyMineable.Count++
	}
	p.inventory.FormattedTotalSize = exptypes.BytesString(uint64(p.inventory.TotalSize))
	p.inventory.Unlock()
	p.mtx.RUnlock()

	// Send address signals after releasing all locks so a slow hub cannot stall
	// concurrent readers or block updates.
	for addr := range txAddresses {
		log.Tracef("Signaling address tx mempool event to hub relays...")
		p.hubSend(pstypes.SigAddressTx, &pstypes.AddressMessage{
			Address: addr,
			TxHash:  hash,
		}, time.Second*10)
	}

	// Broadcast the new transaction.
	log.Tracef("Signaling new tx to hub relays...")
	p.hubSend(pstypes.SigNewTx, &tx, time.Second*10)
	return nil
}

func (p *MempoolMonitor) hubSend(sig pstypes.HubSignal, msg interface{}, timeout time.Duration) {
	for _, sigout := range p.signalOuts {
		select {
		case sigout <- pstypes.HubMessage{Signal: sig, Msg: msg}:
		case <-time.After(timeout):
			log.Errorf("send to signalOuts (%v) failed: Timeout waiting for WebsocketHub.", sig)
		}
	}
}

// Refresh collects mempool data, resets counters ticket counters and the timer,
// but does not dispatch the MempoolDataSavers.
func (p *MempoolMonitor) Refresh() (*StakeData, []exptypes.MempoolTx, *exptypes.MempoolInfo, error) {
	// Collect mempool data (currently ticket fees)
	log.Trace("Gathering new mempool data.")
	stakeData, txs, addrOuts, txnsStore, err := p.collector.Collect()
	if err != nil {
		log.Errorf("mempool data collection failed: %v", err.Error())
		// stakeData is nil when err != nil
		return nil, nil, nil, err
	}

	log.Debugf("%d addresses in mempool pertaining to %d transactions",
		len(addrOuts), len(txnsStore))

	// Pre-sort the txs so other consumers will not have to do it.
	sort.Sort(exptypes.MPTxsByTime(txs))
	inventory := ParseTxns(txs, p.params, &stakeData.LatestBlock)

	// Reset the counter for tickets since last report.
	p.mtx.Lock()
	newTickets := p.mpoolInfo.NumTicketsSinceStatsReport
	p.mpoolInfo.NumTicketsSinceStatsReport = 0

	// Reset the timer and ticket counter.
	p.mpoolInfo.CurrentHeight = uint32(stakeData.LatestBlock.Height)
	p.mpoolInfo.LastCollectTime = stakeData.Time
	p.mpoolInfo.NumTicketPurchasesInMempool = stakeData.Ticketfees.FeeInfoMempool.Number

	// Store the current best block info.
	p.lastBlock = stakeData.LatestBlock
	if p.inventory != nil {
		inventory.Ident = p.inventory.ID() + 1
	}
	p.inventory = inventory

	// Swap the address store and transaction store together, before
	// releasing mtx, so that TxHandler never pairs the new inventory with a
	// stale address store.
	p.addrMap.mtx.Lock()
	p.addrMap.store = addrOuts
	p.txnsStore = txnsStore
	p.addrMap.mtx.Unlock()
	p.mtx.Unlock()

	// Insert new ticket counter into stakeData structure.
	stakeData.NewTickets = uint32(newTickets)

	return stakeData, txs, inventory, err
}

// CollectAndStore collects mempool data, resets counters ticket counters and
// the timer, and dispatches the storers.
func (p *MempoolMonitor) CollectAndStore() error {
	p.collectMtx.Lock()
	defer p.collectMtx.Unlock()

	log.Trace("Gathering new mempool data.")
	stakeData, txs, inv, err := p.Refresh()
	if err != nil {
		log.Errorf("mempool data collection failed: %v", err.Error())
		// stakeData is nil when err != nil
		return err
	}

	// Store mempool stakeData with each registered saver.
	p.dispatchSavers(stakeData, txs, inv)

	return nil
}

func (p *MempoolMonitor) dispatchSavers(stakeData *StakeData, txs []exptypes.MempoolTx, inv *exptypes.MempoolInfo) {
	p.storeMtx.Lock()
	defer p.storeMtx.Unlock()

	var wg sync.WaitGroup
	for _, s := range p.dataSavers {
		if s != nil {
			log.Trace("Saving MP data.")
			// Save data to wherever the saver wants to put it.
			// Deep copy the txs slice so each saver can modify it.
			txsCopy := exptypes.CopyMempoolTxSlice(txs)
			wg.Add(1)
			go func(saver MempoolDataSaver) {
				defer wg.Done()
				saver.StoreMPData(stakeData, txsCopy, inv)
			}(s)
		}
	}
	wg.Wait()
}

// UnconfirmedTxnsForAddress indexes (1) outpoints in mempool that pay to the
// given address, (2) previous outpoint being consumed that paid to the address,
// and (3) all relevant transactions. See txhelpers.AddressOutpoints for more
// information. The number of unconfirmed transactions is also returned. This
// satisfies the rpcutils.MempoolAddressChecker interface for MempoolMonitor.
// The returned AddressOutpoints is a snapshot owned by the caller; it does not
// share its slices or map with the MempoolMonitor's address store.
func (p *MempoolMonitor) UnconfirmedTxnsForAddress(address string) (*txhelpers.AddressOutpoints, int64, error) {
	p.addrMap.mtx.Lock()
	defer p.addrMap.mtx.Unlock()
	addrStore := p.addrMap.store
	if addrStore == nil {
		return nil, 0, fmt.Errorf("uninitialized MempoolAddressStore")
	}

	// Retrieve the AddressOutpoints for this address.
	outs := addrStore[address]
	if outs == nil {
		return txhelpers.NewAddressOutpoints(address), 0, nil
	}

	// Copy the outpoints so that later appends by TxHandler do not race with
	// the caller. The pointed-to OutPoints are never modified.
	snap := &txhelpers.AddressOutpoints{
		Address:   outs.Address,
		Outpoints: append([]*wire.OutPoint(nil), outs.Outpoints...),
		PrevOuts:  append([]txhelpers.PrevOut(nil), outs.PrevOuts...),
		TxnsStore: make(txhelpers.TxnsStore),
	}

	// Fill out the TxnsStore and count unconfirmed transactions. Note that the
	// values stored in TxnsStore are pointers, and they are already allocated
	// and stored in MempoolMonitor.txnsStore. This code makes a similar
	// transaction map for just the transactions related to the address.
	addTx := func(hash chainhash.Hash) {
		if _, found := snap.TxnsStore[hash]; found {
			// This is another (prev)out for an already seen transaction, so
			// there is no need to retrieve it from MempoolMonitor.txnsStore.
			return
		}
		txData := p.txnsStore[hash]
		if txData == nil {
			log.Warnf("Unable to locate in TxnsStore: %v", hash)
			return
		}
		snap.TxnsStore[hash] = txData
	}

	// Process the transaction hashes for the new outpoints.
	for _, op := range snap.Outpoints {
		addTx(op.Hash)
	}

	// Process the transaction hashes for the consumed previous outpoints: the
	// spending transaction and the funding transaction.
	for i := range snap.PrevOuts {
		addTx(snap.PrevOuts[i].TxSpending)
		addTx(snap.PrevOuts[i].PreviousOutpoint.Hash)
	}

	return snap, int64(len(snap.TxnsStore)), nil
}
