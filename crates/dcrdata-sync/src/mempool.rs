//! Lock-free live unconfirmed Decred mempool tracking regular and stake transactions.

use std::collections::{BTreeSet, HashMap, HashSet, VecDeque};
use std::sync::{Arc, RwLock};
use std::time::{SystemTime, UNIX_EPOCH};

use dcrdata_db::{ChainStore, DcrNetwork, TxKind, classify_standalone_tx};
use dcroxide_chainhash::Hash;
use dcroxide_txscript::{Engine, ScriptFlags, is_unspendable};
use dcroxide_wire::MsgTx;
use serde::Serialize;

/// Maximum unconfirmed transactions retained in memory.
const MAX_MEMPOOL_TXS: usize = 5_000;
/// Maximum aggregate serialized transaction bytes retained in memory (`64 MiB`).
pub const MAX_MEMPOOL_BYTES: usize = 64 * 1024 * 1024;
/// Maximum orphan transactions buffered while waiting for an out-of-order 0-conf parent.
const MAX_ORPHAN_TXS: usize = 128;
/// Maximum aggregate bytes retained in the orphan buffer (`4 MiB`).
const MAX_ORPHAN_BYTES: usize = 4 * 1024 * 1024;

fn standard_verify_flags(kind: TxKind) -> ScriptFlags {
    let base = ScriptFlags::DISCOURAGE_UPGRADABLE_NOPS
        | ScriptFlags::VERIFY_CLEAN_STACK
        | ScriptFlags::VERIFY_CHECK_LOCK_TIME_VERIFY
        | ScriptFlags::VERIFY_CHECK_SEQUENCE_VERIFY
        | ScriptFlags::VERIFY_SIG_PUSH_ONLY
        | ScriptFlags::VERIFY_SHA256;
    if matches!(kind, TxKind::TreasuryAdd) {
        base | ScriptFlags::VERIFY_TREASURY
    } else {
        base
    }
}

fn verify_input_script(
    tx: &MsgTx,
    txid: &Hash,
    vin_idx: usize,
    prev_version: u16,
    prev_pk_script: &[u8],
    flags: ScriptFlags,
) -> std::result::Result<(), String> {
    if prev_version != 0 {
        return Err(format!(
            "input {vin_idx} spends non-standard script version {prev_version}"
        ));
    }
    let mut engine = Engine::new(prev_pk_script, tx, vin_idx, flags, prev_version)
        .map_err(|e| format!("input {vin_idx} script invalid: {e}"))?;
    engine.set_tx_hash(txid);
    engine
        .execute()
        .map_err(|e| format!("input {vin_idx} script verification failed: {e}"))
}

/// Validates standalone Decred transaction sanity and rejects block-only (`Coinbase` and
/// `TreasuryBase`) or illegal null-outpoint transactions unsuitable for mempool/P2P relay.
pub fn validate_relay_tx(tx: &MsgTx, network: DcrNetwork) -> std::result::Result<TxKind, String> {
    let max_tx_size = network.params().max_tx_size as u64;
    dcroxide_standalone::check_transaction_sanity(tx, max_tx_size).map_err(|e| e.to_string())?;

    let kind = classify_standalone_tx(tx);
    if matches!(kind, TxKind::Coinbase | TxKind::TreasuryBase) {
        return Err("coinbase and treasurybase transactions cannot be relayed standalone".into());
    }

    let mut seen_outpoints = HashSet::with_capacity(tx.tx_in.len());
    for (vin_idx, inp) in tx.tx_in.iter().enumerate() {
        let op = &inp.previous_out_point;
        let is_null = op.hash == Hash::ZERO && op.index == u32::MAX;
        let allow_stakebase = vin_idx == 0 && matches!(kind, TxKind::Vote | TxKind::TreasurySpend);
        if is_null {
            if !allow_stakebase {
                return Err("transaction input references a null outpoint".into());
            }
        } else if !seen_outpoints.insert((op.hash, op.index)) {
            return Err(format!(
                "duplicate transaction input {}:{}",
                op.hash, op.index
            ));
        }
    }

    Ok(kind)
}

/// Validates a user-submitted HTTP broadcast transaction against active [`ChainStore`] and
/// [`Mempool`] UTXOs, enforcing input existence, unspentness, coinbase/stake maturity, fee
/// non-negativity, and full `dcroxide_txscript` input signature/script execution.
///
/// Prevents prefix-hash (`txid`) mempool pinning where an attacker submits a valid Decred
/// transaction prefix with a bogus witness (`signature_script`).
pub fn validate_broadcast_tx(
    tx: &MsgTx,
    store: &ChainStore,
    mempool: &Mempool,
) -> std::result::Result<TxKind, String> {
    let kind = validate_relay_tx(tx, store.network())?;
    if kind == TxKind::TreasurySpend {
        return Err("treasury spend transactions cannot be broadcast via HTTP relay".into());
    }

    let txid = tx.tx_hash();
    let tip_height = store
        .chain_summary()
        .map_err(|e| e.to_string())?
        .indexed_height
        .unwrap_or(0);
    let coinbase_maturity = u32::from(store.network().params().coinbase_maturity);
    let flags = standard_verify_flags(kind);

    let total_out_atoms: u64 = tx.tx_out.iter().try_fold(0u64, |acc, o| {
        u64::try_from(o.value)
            .ok()
            .and_then(|v| acc.checked_add(v))
            .ok_or_else(|| "transaction output value overflow".to_string())
    })?;

    let mut total_in_atoms = 0u64;
    let mut verified_inputs = 0usize;

    for (vin_idx, inp) in tx.tx_in.iter().enumerate() {
        let op = &inp.previous_out_point;
        if vin_idx == 0 && kind == TxKind::Vote && op.hash == Hash::ZERO && op.index == u32::MAX {
            continue;
        }

        if mempool.is_outpoint_spent_by_other(&op.hash, op.index, &txid) {
            return Err(format!(
                "input {}:{} is already spent in mempool",
                op.hash, op.index
            ));
        }

        let (prev_value, prev_version, prev_pk_script) = if let Some(utxo) = store
            .get_utxo(&op.hash, op.index)
            .map_err(|e| e.to_string())?
        {
            if i8::try_from(utxo.tree).ok() != Some(op.tree) {
                return Err(format!(
                    "input {}:{} tree mismatch (expected {}, got {})",
                    op.hash, op.index, utxo.tree, op.tree
                ));
            }
            if matches!(
                utxo.tx_kind,
                TxKind::Coinbase | TxKind::TreasuryBase | TxKind::Vote | TxKind::Revocation
            ) {
                let spend_height = tip_height.saturating_add(1);
                if spend_height.saturating_sub(utxo.height) < coinbase_maturity {
                    return Err(format!(
                        "input {}:{} has not reached required maturity ({coinbase_maturity})",
                        op.hash, op.index
                    ));
                }
            }
            let Some((loc, prev_tx)) = store.read_tx(&op.hash).map_err(|e| e.to_string())? else {
                return Err(format!("missing parent transaction {}", op.hash));
            };
            if loc.disapproved {
                return Err(format!(
                    "input {}:{} belongs to a disapproved transaction",
                    op.hash, op.index
                ));
            }
            let Some(prev_out) = prev_tx.tx_out.get(op.index as usize) else {
                return Err(format!(
                    "input {}:{} output index out of bounds",
                    op.hash, op.index
                ));
            };
            (
                utxo.value_atoms,
                prev_out.version,
                prev_out.pk_script.clone(),
            )
        } else if let Some(parent_mp) = mempool.get(&op.hash) {
            let Some(prev_out) = parent_mp.tx.tx_out.get(op.index as usize) else {
                return Err(format!(
                    "unconfirmed input {}:{} output index out of bounds",
                    op.hash, op.index
                ));
            };
            if is_unspendable(prev_out.value, &prev_out.pk_script) {
                return Err(format!(
                    "unconfirmed input {}:{} is unspendable",
                    op.hash, op.index
                ));
            }
            let val = u64::try_from(prev_out.value)
                .map_err(|_| format!("negative output value on input {}:{}", op.hash, op.index))?;
            (val, prev_out.version, prev_out.pk_script.clone())
        } else {
            return Err(format!(
                "input {}:{} is missing or already spent",
                op.hash, op.index
            ));
        };

        verify_input_script(tx, &txid, vin_idx, prev_version, &prev_pk_script, flags)?;
        total_in_atoms = total_in_atoms
            .checked_add(prev_value)
            .ok_or_else(|| "transaction input value overflow".to_string())?;
        verified_inputs += 1;
    }

    if verified_inputs == 0 {
        return Err("transaction has no verifiable inputs".into());
    }
    if kind != TxKind::Vote && total_in_atoms < total_out_atoms {
        return Err(format!(
            "transaction inputs ({total_in_atoms}) are less than outputs ({total_out_atoms})"
        ));
    }

    Ok(kind)
}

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

impl MempoolEntry {
    /// Converts this entry into a compact [`MempoolSummary`] for REST/WebSocket feeds.
    pub fn summary(&self) -> MempoolSummary {
        MempoolSummary {
            txid: self.txid.to_string(),
            tx_kind: self.tx_kind.api_name(),
            tx_kind_label: self.tx_kind.label(),
            size: self.size,
            total_out_atoms: self.total_out_atoms,
            fee_atoms: self.fee_atoms,
            first_seen: self.first_seen,
        }
    }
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

struct OrphanEntry {
    tx: MsgTx,
    size: usize,
    first_seen: u64,
    missing_parents: Vec<Hash>,
}

#[derive(Default)]
struct MempoolState {
    entries: HashMap<Hash, Arc<MempoolEntry>>,
    spent_outpoints: HashMap<(Hash, u32), Hash>,
    by_age: BTreeSet<(u64, Hash)>,
    total_bytes: usize,
    orphans: HashMap<Hash, OrphanEntry>,
    orphans_by_parent: HashMap<Hash, Vec<Hash>>,
    orphan_order: VecDeque<Hash>,
    orphan_bytes: usize,
}

impl MempoolState {
    fn insert_entry(&mut self, entry: Arc<MempoolEntry>) {
        let txid = entry.txid;
        for (vin_idx, inp) in entry.tx.tx_in.iter().enumerate() {
            let op = &inp.previous_out_point;
            let is_null = op.hash == Hash::ZERO && op.index == u32::MAX;
            if is_null || (entry.tx_kind == TxKind::Vote && vin_idx == 0) {
                continue;
            }
            self.spent_outpoints.insert((op.hash, op.index), txid);
        }
        self.by_age.insert((entry.first_seen, txid));
        self.total_bytes = self.total_bytes.saturating_add(entry.size);
        self.entries.insert(txid, entry);
    }

    fn remove_entry(&mut self, txid: &Hash) -> Option<Arc<MempoolEntry>> {
        let removed = self.entries.remove(txid)?;
        self.total_bytes = self.total_bytes.saturating_sub(removed.size);
        self.by_age.remove(&(removed.first_seen, *txid));
        for inp in &removed.tx.tx_in {
            let key = (inp.previous_out_point.hash, inp.previous_out_point.index);
            if self.spent_outpoints.get(&key) == Some(txid) {
                self.spent_outpoints.remove(&key);
            }
        }
        Some(removed)
    }

    fn remove_orphan(&mut self, txid: &Hash) -> Option<OrphanEntry> {
        let removed = self.orphans.remove(txid)?;
        self.orphan_bytes = self.orphan_bytes.saturating_sub(removed.size);
        for parent in &removed.missing_parents {
            if let Some(list) = self.orphans_by_parent.get_mut(parent) {
                list.retain(|h| h != txid);
                if list.is_empty() {
                    self.orphans_by_parent.remove(parent);
                }
            }
        }
        Some(removed)
    }

    fn insert_orphan(&mut self, txid: Hash, tx: MsgTx, size: usize, missing_parents: Vec<Hash>) {
        if self.orphans.contains_key(&txid) || size > MAX_ORPHAN_BYTES {
            return;
        }
        while !self.orphans.is_empty()
            && (self.orphans.len() >= MAX_ORPHAN_TXS
                || self.orphan_bytes.saturating_add(size) > MAX_ORPHAN_BYTES)
        {
            let Some(oldest) = self.orphan_order.pop_front() else {
                break;
            };
            let _ = self.remove_orphan(&oldest);
        }
        let first_seen = SystemTime::now()
            .duration_since(UNIX_EPOCH)
            .map_or(0, |d| d.as_secs());
        for &parent in &missing_parents {
            self.orphans_by_parent.entry(parent).or_default().push(txid);
        }
        self.orphan_bytes = self.orphan_bytes.saturating_add(size);
        self.orphan_order.push_back(txid);
        self.orphans.insert(
            txid,
            OrphanEntry {
                tx,
                size,
                first_seen,
                missing_parents,
            },
        );
    }

    fn take_orphans_for_parent(&mut self, parent: &Hash) -> Vec<MsgTx> {
        let Some(child_ids) = self.orphans_by_parent.remove(parent) else {
            return Vec::new();
        };
        let mut out = Vec::with_capacity(child_ids.len());
        for child_id in child_ids {
            if let Some(entry) = self.remove_orphan(&child_id) {
                out.push(entry.tx);
            }
        }
        out
    }
}

/// Thread-safe bounded live mempool.
pub struct Mempool {
    inner: RwLock<MempoolState>,
    max_txs: usize,
    max_bytes: usize,
}

impl Default for Mempool {
    fn default() -> Self {
        Self::new()
    }
}

impl Mempool {
    /// Creates an empty [`Mempool`] with default transaction count (`5,000`) and byte (`64 MiB`) bounds.
    pub fn new() -> Self {
        Self::with_limits(MAX_MEMPOOL_TXS, MAX_MEMPOOL_BYTES)
    }

    /// Creates an empty [`Mempool`] with explicit transaction count and aggregate byte bounds.
    pub fn with_limits(max_txs: usize, max_bytes: usize) -> Self {
        Self {
            inner: RwLock::new(MempoolState::default()),
            max_txs: max_txs.max(1),
            max_bytes: max_bytes.max(1),
        }
    }

    /// Checks whether `(txid, vout)` is already spent by another active mempool transaction
    /// distinct from `ignore_txid`.
    pub fn is_outpoint_spent_by_other(
        &self,
        prev_txid: &Hash,
        prev_vout: u32,
        ignore_txid: &Hash,
    ) -> bool {
        let Ok(guard) = self.inner.read() else {
            return false;
        };
        guard
            .spent_outpoints
            .get(&(*prev_txid, prev_vout))
            .is_some_and(|spender| spender != ignore_txid)
    }

    /// Inserts an unconfirmed transaction if sane, inputs resolve to active UTXOs in `store`
    /// or `self`, and input scripts pass verification. Transactions referencing missing
    /// unconfirmed parents are buffered in a bounded orphan pool and promoted automatically
    /// once their parent arrives.
    pub fn insert(&self, tx: MsgTx, store: &ChainStore) -> Option<Arc<MempoolEntry>> {
        let inserted = self.insert_with_orphans(tx, store);
        inserted.into_iter().next()
    }

    /// Inserts an unconfirmed transaction and returns it along with any buffered orphan
    /// children unlocked by its arrival.
    pub fn insert_with_orphans(&self, tx: MsgTx, store: &ChainStore) -> Vec<Arc<MempoolEntry>> {
        let mut accepted = Vec::new();
        let Some(first) = self.insert_inner(tx, store, false) else {
            return accepted;
        };
        let mut queue = VecDeque::new();
        queue.push_back(first.txid);
        accepted.push(first);

        while let Some(parent_txid) = queue.pop_front() {
            if accepted.len() > MAX_ORPHAN_TXS {
                break;
            }
            let children = {
                let Ok(mut guard) = self.inner.write() else {
                    break;
                };
                guard.take_orphans_for_parent(&parent_txid)
            };
            for child_tx in children {
                if let Some(child_entry) = self.insert_inner(child_tx, store, false) {
                    queue.push_back(child_entry.txid);
                    accepted.push(child_entry);
                }
            }
        }
        accepted
    }

    /// Inserts or replaces an already-validated unconfirmed transaction in the mempool.
    pub fn insert_or_replace(&self, tx: MsgTx, store: &ChainStore) -> Option<Arc<MempoolEntry>> {
        self.insert_inner(tx, store, true)
    }

    fn insert_inner(
        &self,
        tx: MsgTx,
        store: &ChainStore,
        replace_existing: bool,
    ) -> Option<Arc<MempoolEntry>> {
        let tx_kind = validate_relay_tx(&tx, store.network()).ok()?;
        let size = tx.serialize_size();
        if size > self.max_bytes {
            return None;
        }

        let txid = tx.tx_hash();
        if !replace_existing
            && let Ok(guard) = self.inner.read()
            && guard.entries.contains_key(&txid)
        {
            return None;
        }

        let flags = standard_verify_flags(tx_kind);
        let total_out_atoms: u64 = tx
            .tx_out
            .iter()
            .fold(0u64, |acc, o| acc.saturating_add(o.value.max(0) as u64));

        let mut missing_parents: Vec<Hash> = Vec::new();
        let mut verified_inputs = 0usize;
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
                    if !replace_existing
                        && self.is_outpoint_spent_by_other(&op.hash, op.index, &txid)
                    {
                        return None;
                    }
                    if let Ok(Some(utxo)) = store.get_utxo(&op.hash, op.index) {
                        let Ok(Some((loc, prev_tx))) = store.read_tx(&op.hash) else {
                            return None;
                        };
                        if loc.disapproved {
                            return None;
                        }
                        let prev_out = prev_tx.tx_out.get(op.index as usize)?;
                        if !replace_existing
                            && verify_input_script(
                                &tx,
                                &txid,
                                vin_idx,
                                prev_out.version,
                                &prev_out.pk_script,
                                flags,
                            )
                            .is_err()
                        {
                            return None;
                        }
                        sum = sum.saturating_add(utxo.value_atoms);
                        verified_inputs += 1;
                    } else if let Some(parent_mp) = self.get(&op.hash) {
                        let prev_out = parent_mp.tx.tx_out.get(op.index as usize)?;
                        if is_unspendable(prev_out.value, &prev_out.pk_script) {
                            return None;
                        }
                        if !replace_existing
                            && verify_input_script(
                                &tx,
                                &txid,
                                vin_idx,
                                prev_out.version,
                                &prev_out.pk_script,
                                flags,
                            )
                            .is_err()
                        {
                            return None;
                        }
                        sum = sum.saturating_add(prev_out.value.max(0) as u64);
                        verified_inputs += 1;
                    } else {
                        // If the parent is already confirmed (and not disapproved) in `store`,
                        // this outpoint is already spent or invalid — reject instead of buffering.
                        if let Ok(Some(loc)) = store.get_tx_loc(&op.hash)
                            && !loc.disapproved
                        {
                            return None;
                        }
                        if !missing_parents.contains(&op.hash) {
                            missing_parents.push(op.hash);
                        }
                    }
                }
                sum
            }
        };

        if !missing_parents.is_empty() {
            if !replace_existing && let Ok(mut guard) = self.inner.write() {
                guard.insert_orphan(txid, tx, size, missing_parents);
            }
            return None;
        }

        if tx_kind != TxKind::TreasurySpend {
            if verified_inputs == 0 {
                return None;
            }
            if tx_kind != TxKind::Vote && total_in_atoms < total_out_atoms {
                return None;
            }
        }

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
        if guard.entries.contains_key(&txid) {
            if !replace_existing {
                return None;
            }
            guard.remove_entry(&txid);
        }
        // Re-check for a concurrent double-spend under the write lock.
        if !replace_existing {
            for (vin_idx, inp) in entry.tx.tx_in.iter().enumerate() {
                let op = &inp.previous_out_point;
                let is_null = op.hash == Hash::ZERO && op.index == u32::MAX;
                if is_null || (tx_kind == TxKind::Vote && vin_idx == 0) {
                    continue;
                }
                if guard
                    .spent_outpoints
                    .get(&(op.hash, op.index))
                    .is_some_and(|spender| spender != &txid)
                {
                    return None;
                }
            }
        }
        while !guard.entries.is_empty()
            && (guard.entries.len() >= self.max_txs
                || guard.total_bytes.saturating_add(size) > self.max_bytes)
        {
            let Some(&(_, oldest_key)) = guard.by_age.first() else {
                break;
            };
            guard.remove_entry(&oldest_key);
        }
        guard.insert_entry(Arc::clone(&entry));
        Some(entry)
    }

    /// Returns whether `txid` is currently tracked in the mempool.
    pub fn contains(&self, txid: &Hash) -> bool {
        self.inner
            .read()
            .is_ok_and(|g| g.entries.contains_key(txid))
    }

    /// Looks up a single mempool transaction by `txid`.
    pub fn get(&self, txid: &Hash) -> Option<Arc<MempoolEntry>> {
        self.inner
            .read()
            .ok()
            .and_then(|g| g.entries.get(txid).cloned())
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
            if guard.remove_entry(id).is_some() {
                removed += 1;
            }
            let _ = guard.remove_orphan(id);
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
        let expired: Vec<Hash> = guard
            .by_age
            .iter()
            .take_while(|&&(ts, _)| ts < cutoff)
            .map(|&(_, id)| id)
            .collect();
        let mut removed = 0usize;
        for id in expired {
            if guard.remove_entry(&id).is_some() {
                removed += 1;
            }
        }
        let expired_orphans: Vec<Hash> = guard
            .orphans
            .iter()
            .filter_map(|(&id, e)| (e.first_seen < cutoff).then_some(id))
            .collect();
        for id in expired_orphans {
            let _ = guard.remove_orphan(&id);
        }
        let MempoolState {
            orphans,
            orphan_order,
            ..
        } = &mut *guard;
        orphan_order.retain(|id| orphans.contains_key(id));
        removed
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

        let mut entries: Vec<&Arc<MempoolEntry>> = guard.entries.values().collect();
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
