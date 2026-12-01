package swap

import (
	"testing"

	"github.com/btcsuite/btcd/chaincfg"
	"github.com/btcsuite/btcd/chaincfg/chainhash"
	"github.com/btcsuite/btcd/txscript"
	"github.com/btcsuite/btcd/wire"
)

func TestMsgTxAtomicSwapsInfoOutOfBoundsVinNoPanic(t *testing.T) {
	// P2WSH scriptPubKey: OP_0 <32-byte witness script hash>.
	p2wsh, err := txscript.NewScriptBuilder().
		AddOp(txscript.OP_0).
		AddData(make([]byte, 32)).
		Script()
	if err != nil {
		t.Fatal(err)
	}

	contractTx := wire.NewMsgTx(wire.TxVersion)
	contractTx.AddTxIn(wire.NewTxIn(&wire.OutPoint{Hash: chainhash.Hash{1}, Index: 0}, nil, nil))
	contractTx.AddTxOut(wire.NewTxOut(1e8, p2wsh))

	spenderTx := wire.NewMsgTx(wire.TxVersion)
	// spenderTx has 0 inputs while spender.Vin is 5 -> must skip, not panic.
	spenders := map[uint32]*OutputSpenderTxOut{
		0: {Tx: spenderTx, Vin: 5},
	}

	if _, err := MsgTxAtomicSwapsInfo(contractTx, spenders, &chaincfg.MainNetParams); err != nil {
		t.Fatalf("unexpected error for skipped invalid spender Vin: %v", err)
	}
}
