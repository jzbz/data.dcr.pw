//! Lock-free live unconfirmed Decred mempool tracking regular and stake transactions.

use std::collections::HashMap;
use std::sync::{Arc, RwLock};
use std::time::{SystemTime, UNIX_EPOCH};

use dcrdata_db::{ChainStore, TxKind, classify_standalone_tx};
use dcroxide_chainhash::Hash;
use dcroxide_wire::MsgTx;
use serde::Serialize;

/// Maximum unconfirmed transactions retained in memory.
const MAX_MEMPOOL_TXS: usize = 5_000;

/// Single live transaction held in the explorer mempool.
#[derive(Debug, Clone)]
pub struct MempoolEntry {
    /// Transaction hash.
    pub txid: Hash,
    /// Decoded Decred transaction.
    pub tx: MsgTx,
    /// Classified Decred transaction kind (`Regular`, `Ticket`, `Vote`, `Revocation`, `TAdd`, `TSpend`).
    pub tx_kind: TxKind,
    /// Serialized wire size in bytes.
    pub size: usize,
    /// Sum of inputs in atoms.
    pub total_in_atoms: u64,
    /// Sum of outputs in atoms.
    pub total_out_atoms: u64,
    /// Estimated fee in atoms.
    pub fee_atoms: u64,
    /// Unix timestamp (seconds) when first observed.
    pub first_seen: u64,
}

/// Serializable compact mempool transaction summary for REST/WebSocket APIs.
#[derive(Debug, Clone, Serialize)]
pub struct MempoolSummary {
    /// Display hex txid.
    pub txid: String,
    /// Short tx kind identifier (`regular`, `ticket`, `vote`, `revocation`, `tadd`, `tspend`).
    pub tx_kind: &'static str,
    /// Display label (`Regular`, `Ticket`, `Vote`, `Revocation`, `TAdd`, `TSpend`).
    pub tx_kind_label: &'static str,
    /// Serialized size in bytes.
    pub size: usize,
    /// Total output value in atoms.
    pub total_out_atoms: u64,
    /// Fee in atoms.
    pub fee_atoms: u64,
    /// Unix timestamp first observed.
    pub first_seen: u64,
}

/// Point-in-time snapshot of the live mempool.
#[derive(Debug, Clone, Default, Serialize)]
pub struct MempoolSnapshot {
    /// Total unconfirmed transactions currently held.
    pub tx_count: usize,
    /// Total serialized bytes across all mempool transactions.
    pub total_bytes: usize,
    /// Total estimated fees in atoms.
    pub total_fees_atoms: u64,
    /// Unconfirmed stakeholder votes (`SSGen`).
    pub vote_count: usize,
    /// Unconfirmed ticket purchases (`SStx`).
    pub ticket_count: usize,
    /// Unconfirmed ticket revocations (`SSRtx`).
    pub revocation_count: usize,
    /// Most recent transactions sorted newest-first.
    pub txs: Vec<MempoolSummary>,
}

/// Thread-safe bounded live mempool.
#[derive(Default)]
pub struct Mempool {
    inner: RwLock<HashMap<Hash, Arc<MempoolEntry>>>,
}

impl Mempool {
    /// Creates an empty [`Mempool`].
    pub fn new() -> Self {
        Self::default()
    }

    /// Inserts an unconfirmed transaction if not already tracked, resolving input values from
    /// `store` (falling back to Decred's witness `value_in` for unconfirmed parent chains).
    pub fn insert(&self, tx: MsgTx, store: &ChainStore) -> Option<Arc<MempoolEntry>> {
        let txid = tx.tx_hash();
        if let Ok(guard) = self.inner.read()
            && guard.contains_key(&txid)
        {
            return None;
        }

        let tx_kind = classify_standalone_tx(&tx);
        let size = tx.serialize_size();
        let total_out_atoms: u64 = tx
            .tx_out
            .iter()
            .fold(0u64, |acc, o| acc.saturating_add(o.value.max(0) as u64));

        let total_in_atoms = match tx_kind {
            TxKind::Coinbase | TxKind::TreasuryBase => total_out_atoms,
            TxKind::TreasurySpend => tx.tx_in.first().map_or(0, |i| i.value_in.max(0) as u64),
            _ => {
                let mut sum = 0u64;
                for (vin_idx, inp) in tx.tx_in.iter().enumerate() {
                    if tx_kind == TxKind::Vote && vin_idx == 0 {
                        sum = sum.saturating_add(inp.value_in.max(0) as u64);
                        continue;
                    }
                    let op = &inp.previous_out_point;
                    if let Ok(Some(utxo)) = store.get_utxo(&op.hash, op.index) {
                        sum = sum.saturating_add(utxo.value_atoms);
                    } else if inp.value_in > 0 {
                        sum = sum.saturating_add(inp.value_in as u64);
                    }
                }
                sum
            }
        };

        let fee_atoms = if matches!(
            tx_kind,
            TxKind::Coinbase | TxKind::TreasuryBase | TxKind::Vote
        ) {
            0
        } else {
            total_in_atoms.saturating_sub(total_out_atoms)
        };

        let first_seen = SystemTime::now()
            .duration_since(UNIX_EPOCH)
            .map_or(0, |d| d.as_secs());

        let entry = Arc::new(MempoolEntry {
            txid,
            tx,
            tx_kind,
            size,
            total_in_atoms,
            total_out_atoms,
            fee_atoms,
            first_seen,
        });

        let Ok(mut guard) = self.inner.write() else {
            return None;
        };
        if guard.contains_key(&txid) {
            return None;
        }
        if guard.len() >= MAX_MEMPOOL_TXS
            && let Some(oldest_key) = guard
                .iter()
                .min_by_key(|(_, e)| e.first_seen)
                .map(|(k, _)| *k)
        {
            guard.remove(&oldest_key);
        }
        guard.insert(txid, Arc::clone(&entry));
        Some(entry)
    }

    /// Returns whether `txid` is currently tracked in the mempool.
    pub fn contains(&self, txid: &Hash) -> bool {
        self.inner.read().is_ok_and(|g| g.contains_key(txid))
    }

    /// Looks up a single mempool transaction by `txid`.
    pub fn get(&self, txid: &Hash) -> Option<Arc<MempoolEntry>> {
        self.inner.read().ok().and_then(|g| g.get(txid).cloned())
    }

    /// Removes confirmed transactions after a block batch commits.
    pub fn evict_confirmed(&self, txids: &[Hash]) -> usize {
        if txids.is_empty() {
            return 0;
        }
        let Ok(mut guard) = self.inner.write() else {
            return 0;
        };
        let mut removed = 0usize;
        for id in txids {
            if guard.remove(id).is_some() {
                removed += 1;
            }
        }
        removed
    }

    /// Prunes stale mempool entries older than `max_age_secs`.
    pub fn prune_older_than(&self, max_age_secs: u64) -> usize {
        let now = SystemTime::now()
            .duration_since(UNIX_EPOCH)
            .map_or(0, |d| d.as_secs());
        let cutoff = now.saturating_sub(max_age_secs);
        let Ok(mut guard) = self.inner.write() else {
            return 0;
        };
        let before = guard.len();
        guard.retain(|_, e| e.first_seen >= cutoff);
        before.saturating_sub(guard.len())
    }

    /// Builds a sorted [`MempoolSnapshot`] (newest-first).
    pub fn snapshot(&self) -> MempoolSnapshot {
        let Ok(guard) = self.inner.read() else {
            return MempoolSnapshot::default();
        };

        let mut total_bytes = 0usize;
        let mut total_fees_atoms = 0u64;
        let mut vote_count = 0usize;
        let mut ticket_count = 0usize;
        let mut revocation_count = 0usize;

        let mut entries: Vec<&Arc<MempoolEntry>> = guard.values().collect();
        entries.sort_by(|a, b| b.first_seen.cmp(&a.first_seen).then(a.txid.cmp(&b.txid)));

        let mut txs = Vec::with_capacity(entries.len());
        for e in entries {
            total_bytes = total_bytes.saturating_add(e.size);
            total_fees_atoms = total_fees_atoms.saturating_add(e.fee_atoms);
            match e.tx_kind {
                TxKind::Vote => vote_count += 1,
                TxKind::Ticket => ticket_count += 1,
                TxKind::Revocation => revocation_count += 1,
                _ => {}
            }
            txs.push(MempoolSummary {
                txid: e.txid.to_string(),
                tx_kind: e.tx_kind.api_name(),
                tx_kind_label: e.tx_kind.label(),
                size: e.size,
                total_out_atoms: e.total_out_atoms,
                fee_atoms: e.fee_atoms,
                first_seen: e.first_seen,
            });
        }

        MempoolSnapshot {
            tx_count: txs.len(),
            total_bytes,
            total_fees_atoms,
            vote_count,
            ticket_count,
            revocation_count,
            txs,
        }
    }
}
