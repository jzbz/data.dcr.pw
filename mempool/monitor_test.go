// Copyright (c) 2026, The Decred developers
// See LICENSE for details.

package mempool

import (
	"bytes"
	"context"
	"encoding/hex"
	"sync"
	"testing"
	"time"

	"github.com/decred/dcrd/chaincfg/chainhash"
	"github.com/decred/dcrd/chaincfg/v3"
	chainjson "github.com/decred/dcrd/rpc/jsonrpc/types/v4"
	"github.com/decred/dcrd/wire"

	exptypes "github.com/decred/dcrdata/v8/explorer/types"
	pstypes "github.com/decred/dcrdata/v8/pubsub/types"
	"github.com/decred/dcrdata/v8/txhelpers"
)

func testHash(b byte) chainhash.Hash {
	var h chainhash.Hash
	h[0] = b
	return h
}

func TestUnconfirmedTxnsForAddressSnapshot(t *testing.T) {
	const addr = "DsTestAddress"
	fundHash, spendHash, outHash := testHash(1), testHash(2), testHash(3)

	stored := &txhelpers.AddressOutpoints{
		Address:   addr,
		Outpoints: []*wire.OutPoint{wire.NewOutPoint(&outHash, 0, wire.TxTreeRegular)},
		PrevOuts: []txhelpers.PrevOut{{
			TxSpending:       spendHash,
			PreviousOutpoint: wire.NewOutPoint(&fundHash, 1, wire.TxTreeRegular),
		}},
	}

	p := &MempoolMonitor{
		// fundHash is deliberately absent.
		txnsStore: txhelpers.TxnsStore{
			spendHash: {Tx: wire.NewMsgTx()},
			outHash:   {Tx: wire.NewMsgTx()},
		},
	}
	p.addrMap.store = txhelpers.MempoolAddressStore{addr: stored}

	outs, n, err := p.UnconfirmedTxnsForAddress(addr)
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 || len(outs.TxnsStore) != 2 {
		t.Fatalf("expected 2 transactions, got n=%d, len=%d", n, len(outs.TxnsStore))
	}
	for h, tx := range outs.TxnsStore {
		if tx == nil {
			t.Errorf("nil transaction stored for %v", h)
		}
	}
	if len(outs.Outpoints) != 1 || len(outs.PrevOuts) != 1 {
		t.Fatalf("wrong outpoint counts: %d, %d", len(outs.Outpoints), len(outs.PrevOuts))
	}

	// Modifying the result must not affect the address store.
	outs.Outpoints[0] = nil
	outs.PrevOuts[0].InputIndex = 5
	outs.TxnsStore[fundHash] = nil
	if stored.Outpoints[0] == nil || stored.PrevOuts[0].InputIndex != 0 {
		t.Errorf("result shares slices with the address store")
	}
	if stored.TxnsStore != nil {
		t.Errorf("address store entry was modified")
	}

	// Unknown address.
	outs, n, err = p.UnconfirmedTxnsForAddress("DsOther")
	if err != nil || n != 0 || outs == nil || outs.Address != "DsOther" {
		t.Errorf("unexpected result for unknown address: %v, %d, %v", outs, n, err)
	}
}

// TestUnconfirmedTxnsForAddressConcurrent mirrors the writes TxHandler makes
// under addrMap.mtx while callers read lookup results without any lock. Run
// with -race.
func TestUnconfirmedTxnsForAddressConcurrent(t *testing.T) {
	const addr = "DsTestAddress"
	p := &MempoolMonitor{txnsStore: make(txhelpers.TxnsStore)}
	p.addrMap.store = txhelpers.MempoolAddressStore{
		addr: {Address: addr},
	}

	const n = 200
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < n; i++ {
			h := testHash(byte(i))
			h[1] = byte(i >> 8)
			p.addrMap.mtx.Lock()
			outs := p.addrMap.store[addr]
			outs.Outpoints = append(outs.Outpoints, wire.NewOutPoint(&h, 0, wire.TxTreeRegular))
			p.txnsStore[h] = &txhelpers.TxWithBlockData{Tx: wire.NewMsgTx()}
			p.addrMap.mtx.Unlock()
		}
	}()

	for i := 0; i < n; i++ {
		outs, _, err := p.UnconfirmedTxnsForAddress(addr)
		if err != nil {
			t.Fatal(err)
		}
		for _, op := range outs.Outpoints {
			if _, ok := outs.TxnsStore[op.Hash]; !ok {
				t.Errorf("missing transaction %v", op.Hash)
			}
		}
	}
	wg.Wait()
}

type slowFirstSaver struct {
	mtx        sync.Mutex
	lastHeight int64
	done       chan struct{}
}

func (s *slowFirstSaver) StoreMPData(_ *StakeData, _ []exptypes.MempoolTx, inv *exptypes.MempoolInfo) {
	if inv.LastBlockHeight == 1 {
		time.Sleep(40 * time.Millisecond)
	}
	s.mtx.Lock()
	s.lastHeight = inv.LastBlockHeight
	s.mtx.Unlock()
	if inv.LastBlockHeight == 1 {
		close(s.done)
	}
}

func TestDispatchSaversDoesNotOverwriteNewerSnapshot(t *testing.T) {
	saver := &slowFirstSaver{done: make(chan struct{})}
	p := &MempoolMonitor{dataSavers: []MempoolDataSaver{saver}}

	p.dispatchSavers(nil, nil, &exptypes.MempoolInfo{MempoolShort: exptypes.MempoolShort{LastBlockHeight: 1}})
	p.dispatchSavers(nil, nil, &exptypes.MempoolInfo{MempoolShort: exptypes.MempoolShort{LastBlockHeight: 2}})

	<-saver.done
	saver.mtx.Lock()
	got := saver.lastHeight
	saver.mtx.Unlock()
	if got != 2 {
		t.Fatalf("stale snapshot overwrote newer snapshot: lastHeight = %d, want 2", got)
	}
}

type blockingTxPromise struct {
	started chan struct{}
	release chan struct{}
	res     *chainjson.TxRawResult
}

func (b *blockingTxPromise) Receive() (*chainjson.TxRawResult, error) {
	close(b.started)
	<-b.release
	return b.res, nil
}

type blockingNodeClient struct {
	NodeClient
	promise *blockingTxPromise
}

func (c *blockingNodeClient) GetRawTransactionVerbosePromise(_ context.Context, _ *chainhash.Hash) txhelpers.VerboseTxReceiver {
	return c.promise
}

func TestTxHandlerDoesNotHoldLocksDuringRPCOrHubSend(t *testing.T) {
	params := chaincfg.MainNetParams()

	// Valid P2PKH pkScript (OP_DUP OP_HASH160 <20-byte hash> OP_EQUALVERIFY OP_CHECKSIG).
	p2pkh := []byte{
		0x76, 0xa9, 0x14,
		1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20,
		0x88, 0xac,
	}

	prevTx := wire.NewMsgTx()
	prevTx.AddTxIn(wire.NewTxIn(wire.NewOutPoint(&chainhash.Hash{}, wire.MaxPrevOutIndex, wire.TxTreeRegular), 0, nil))
	prevTx.AddTxOut(wire.NewTxOut(1e8, p2pkh))
	var prevBuf bytes.Buffer
	if err := prevTx.Serialize(&prevBuf); err != nil {
		t.Fatalf("prevTx.Serialize: %v", err)
	}
	prevHash := prevTx.TxHash()

	spendTx := wire.NewMsgTx()
	spendTx.AddTxIn(wire.NewTxIn(wire.NewOutPoint(&prevHash, 0, wire.TxTreeRegular), 0, nil))
	spendTx.AddTxOut(wire.NewTxOut(9e7, p2pkh))
	var spendBuf bytes.Buffer
	if err := spendTx.Serialize(&spendBuf); err != nil {
		t.Fatalf("spendTx.Serialize: %v", err)
	}

	promise := &blockingTxPromise{
		started: make(chan struct{}),
		release: make(chan struct{}),
		res: &chainjson.TxRawResult{
			Txid: prevHash.String(),
			Hex:  hex.EncodeToString(prevBuf.Bytes()),
		},
	}

	// Unbuffered signal channel so hubSend blocks until the test drains it.
	sigCh := make(chan pstypes.HubMessage)

	inv := &exptypes.MempoolInfo{
		MempoolShort: exptypes.MempoolShort{
			InvRegular: make(map[string]struct{}),
			InvStake:   make(map[string]struct{}),
		},
	}
	p := &MempoolMonitor{
		params:     params,
		inventory:  inv,
		collector:  &DataCollector{dcrdChainSvr: &blockingNodeClient{promise: promise}},
		signalOuts: []chan<- pstypes.HubMessage{sigCh},
		txnsStore:  make(txhelpers.TxnsStore),
	}
	p.addrMap.store = make(txhelpers.MempoolAddressStore)

	rawTx := &chainjson.TxRawResult{
		Txid: spendTx.TxHash().String(),
		Hex:  hex.EncodeToString(spendBuf.Bytes()),
		Time: 100,
	}

	errCh := make(chan error, 1)
	go func() {
		errCh <- p.TxHandler(rawTx)
	}()

	// Wait until TxHandler is blocked inside the prevout RPC.
	select {
	case <-promise.started:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for prevout RPC to start")
	}

	// Readers must not block while the prevout RPC is in flight.
	readOK := make(chan struct{})
	go func() {
		p.inventory.RLock()
		p.inventory.RUnlock()
		_, _, _ = p.UnconfirmedTxnsForAddress("DsTestAddress")
		close(readOK)
	}()
	select {
	case <-readOK:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("readers blocked while TxHandler awaited prevout RPC")
	}

	// Release RPC; TxHandler should commit state and then block on sigCh
	// without holding p.inventory or p.addrMap.mtx.
	close(promise.release)

	// Wait until the transaction appears in inventory (proving commit finished
	// and locks were released before hubSend completes).
	deadline := time.Now().Add(2 * time.Second)
	for {
		p.inventory.RLock()
		numReg := p.inventory.NumRegular
		p.inventory.RUnlock()
		if numReg == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("inventory lock remained held or commit did not finish while hubSend blocked")
		}
		time.Sleep(5 * time.Millisecond)
	}

	// Drain SigAddressTx and SigNewTx from the unbuffered hub channel.
	var gotAddrSig, gotNewTxSig bool
	for !(gotAddrSig && gotNewTxSig) {
		select {
		case msg := <-sigCh:
			switch msg.Signal {
			case pstypes.SigAddressTx:
				gotAddrSig = true
			case pstypes.SigNewTx:
				gotNewTxSig = true
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for hub signals: gotAddr=%v gotNewTx=%v", gotAddrSig, gotNewTxSig)
		}
	}

	if err := <-errCh; err != nil {
		t.Fatalf("TxHandler returned error: %v", err)
	}
}
