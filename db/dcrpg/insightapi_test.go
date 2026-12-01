// Copyright (c) 2019-2021, The Decred developers
// See LICENSE for details.

package dcrpg

import (
	"reflect"
	"testing"

	"github.com/decred/dcrd/chaincfg/chainhash"

	"github.com/decred/dcrdata/v8/db/dbtypes"
)

func Test_mergeAddressTxns(t *testing.T) {
	row := func(b byte, blockTime int64) *dbtypes.AddressRowMerged {
		return &dbtypes.AddressRowMerged{TxHash: dbtypes.ChainHash{b}, TxBlockTime: blockTime}
	}
	hashes := func(bs ...byte) []chainhash.Hash {
		var hs []chainhash.Hash
		for _, b := range bs {
			hs = append(hs, chainhash.Hash{b})
		}
		return hs
	}

	tests := []struct {
		name       string
		rows       [][]*dbtypes.AddressRowMerged
		recent     int64
		wantTxs    []chainhash.Hash
		wantRecent []chainhash.Hash
	}{
		{
			name:       "single address keeps its order",
			rows:       [][]*dbtypes.AddressRowMerged{{row(3, 30), row(2, 20), row(1, 10)}},
			recent:     15,
			wantTxs:    hashes(3, 2, 1),
			wantRecent: hashes(3, 2),
		},
		{
			// Transaction 2 involves both addresses.
			name: "shared transaction listed once, newest first",
			rows: [][]*dbtypes.AddressRowMerged{
				{row(4, 40), row(2, 20)},
				{row(3, 30), row(2, 20), row(1, 10)},
			},
			recent:     25,
			wantTxs:    hashes(4, 3, 2, 1),
			wantRecent: hashes(4, 3),
		},
		{
			name: "equal block times keep address order",
			rows: [][]*dbtypes.AddressRowMerged{
				{row(5, 10)},
				{row(6, 10)},
			},
			recent:  10,
			wantTxs: hashes(5, 6),
		},
		{
			name:    "no rows",
			rows:    [][]*dbtypes.AddressRowMerged{{}, {}},
			wantTxs: []chainhash.Hash{},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			txs, recent := mergeAddressTxns(tt.rows, tt.recent)
			if !reflect.DeepEqual(txs, tt.wantTxs) {
				t.Errorf("txs = %v, want %v", txs, tt.wantTxs)
			}
			if !reflect.DeepEqual(recent, tt.wantRecent) {
				t.Errorf("recentTxs = %v, want %v", recent, tt.wantRecent)
			}
		})
	}
}
