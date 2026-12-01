package txhelpers

import (
	"testing"

	"github.com/decred/dcrd/chaincfg/chainhash"
	"github.com/decred/dcrd/chaincfg/v3"
	"github.com/decred/dcrd/txscript/v4"
	"github.com/decred/dcrd/txscript/v4/stdaddr"
	"github.com/decred/dcrd/wire"
)

func buildTestSwapContract(t *testing.T) []byte {
	t.Helper()
	secretHash := make([]byte, 32)
	secretHash[0] = 0xaa
	recip := make([]byte, 20)
	recip[0] = 0x11
	refund := make([]byte, 20)
	refund[0] = 0x22

	b := txscript.NewScriptBuilder()
	b.AddOp(txscript.OP_IF)
	b.AddOp(txscript.OP_SIZE)
	b.AddInt64(32)
	b.AddOp(txscript.OP_EQUALVERIFY)
	b.AddOp(txscript.OP_SHA256)
	b.AddData(secretHash)
	b.AddOp(txscript.OP_EQUALVERIFY)
	b.AddOp(txscript.OP_DUP)
	b.AddOp(txscript.OP_HASH160)
	b.AddData(recip)
	b.AddOp(txscript.OP_ELSE)
	b.AddInt64(1_700_000_000)
	b.AddOp(txscript.OP_CHECKLOCKTIMEVERIFY)
	b.AddOp(txscript.OP_DROP)
	b.AddOp(txscript.OP_DUP)
	b.AddOp(txscript.OP_HASH160)
	b.AddData(refund)
	b.AddOp(txscript.OP_ENDIF)
	b.AddOp(txscript.OP_EQUALVERIFY)
	b.AddOp(txscript.OP_CHECKSIG)
	script, err := b.Script()
	if err != nil {
		t.Fatalf("build swap contract: %v", err)
	}
	return script
}

func TestSwapBranchOpcodeIndexAndOutpointCheck(t *testing.T) {
	params := chaincfg.MainNetParams()
	contract := buildTestSwapContract(t)
	sig := make([]byte, 64)
	pk := make([]byte, 33)
	secret := make([]byte, 32)

	// Invalid redeem-like script with OP_FALSE at tokenIndex 3 (after secret).
	bBadRefund := txscript.NewScriptBuilder()
	bBadRefund.AddData(sig).AddData(pk).AddData(secret).AddOp(txscript.OP_FALSE).AddData(contract)
	badRefundScript, err := bBadRefund.Script()
	if err != nil {
		t.Fatal(err)
	}
	if data, _, _, _, err := ExtractSwapDataFromInputScript(badRefundScript, params); err != nil || data != nil {
		t.Fatalf("expected OP_FALSE at tokenIndex 3 to be rejected, got data=%v err=%v", data, err)
	}

	// Valid redeem (OP_TRUE at tokenIndex 3) and valid refund (OP_FALSE at tokenIndex 2).
	bRedeem := txscript.NewScriptBuilder()
	bRedeem.AddData(sig).AddData(pk).AddData(secret).AddOp(txscript.OP_TRUE).AddData(contract)
	redeemScript, err := bRedeem.Script()
	if err != nil {
		t.Fatal(err)
	}
	if data, _, _, isRefund, err := ExtractSwapDataFromInputScript(redeemScript, params); err != nil || data == nil || isRefund {
		t.Fatalf("valid redeem rejected: data=%v isRefund=%v err=%v", data, isRefund, err)
	}

	// MsgTxAtomicSwapsInfo must reject a spender whose PreviousOutPoint.Index
	// does not match the vout index even when the hash matches.
	p2shAddr, err := stdaddr.NewAddressScriptHash(0, contract, params)
	if err != nil {
		t.Fatal(err)
	}
	_, p2shScript := p2shAddr.PaymentScript()

	contractTx := wire.NewMsgTx()
	contractTx.AddTxIn(wire.NewTxIn(&wire.OutPoint{Hash: chainhash.Hash{1}, Index: 0}, 0, nil))
	contractTx.AddTxOut(wire.NewTxOut(1e8, p2shScript))
	contractTx.AddTxOut(wire.NewTxOut(1e8, p2shScript))
	contractHash := contractTx.TxHash()

	spenderTx := wire.NewMsgTx()
	// Spends vout 1, NOT vout 0.
	spenderTx.AddTxIn(wire.NewTxIn(&wire.OutPoint{Hash: contractHash, Index: 1}, 1e8, redeemScript))

	spenders := map[uint32]*OutputSpenderTxOut{
		0: {Tx: spenderTx, Vin: 0},
	}
	if _, err := MsgTxAtomicSwapsInfo(contractTx, spenders, params); err == nil {
		t.Fatal("MsgTxAtomicSwapsInfo accepted spender pointing at wrong outpoint index (1 instead of 0)")
	}
}
