//! Header-first P2P sync, checkpoint validation, chainwork comparison, and
//! full cryptographic BLAKE-256 / DCP-0011 BLAKE3 PoW verification on every header.

use std::net::{IpAddr, Ipv4Addr, Ipv6Addr, SocketAddr};
use std::time::{Duration, Instant};

use dcrdata_db::{ChainStore, DcrNetwork, HeaderMeta, PowEra};
use dcroxide_chainhash::Hash;
use dcroxide_wire::{
    BlockHeader, BlockLocator, MAX_BLOCK_HEADERS_PER_MSG, Message, MsgGetHeaders, MsgNotFound,
    NetAddressType,
};
use tokio::sync::watch;
use tracing::{info, warn};

use crate::checkpoints::{
    add_u256_be, block_work_from_bits, highest_checkpoint_at_or_below, verify_checkpoint,
};
use crate::error::{Result, SyncError};
use crate::peer_pool::is_routable_clearnet;
use crate::wire_io::{PeerConnection, net_addr_to_socket};

/// Maximum number of clearnet peers harvested into [`HeaderSyncReport::discovered_peers`].
const MAX_DISCOVERED_PEERS: usize = 256;
/// Overall wall-clock deadline while waiting for a single `headers` reply.
const HEADER_REPLY_DEADLINE: Duration = Duration::from_secs(60);
/// Maximum non-`headers` frames tolerated while waiting for a single `headers` reply.
const MAX_NON_MATCHING_FRAMES: usize = 256;

/// Verifies cryptographic Proof-of-Work for a Decred [`BlockHeader`] at `height` on `network`,
/// automatically selecting BLAKE-256 (`pow_hash_v1`) pre-DCP-0011 or BLAKE3 (`pow_hash_v2`)
/// at and after DCP-0011 activation.
pub fn verify_header_pow(header: &BlockHeader, height: u32, network: DcrNetwork) -> Result<PowEra> {
    if header.height != height {
        return Err(SyncError::Protocol(format!(
            "header height mismatch: expected {height}, got {}",
            header.height
        )));
    }
    let pow_era = PowEra::for_height(network, height);
    if height == 0 {
        return Ok(pow_era);
    }
    let pow_hash = match pow_era {
        PowEra::Blake256 => header.pow_hash_v1(),
        PowEra::Blake3 => header.pow_hash_v2(),
    };
    let pow_limit = dcroxide_standalone::compact_to_big(network.params().pow_limit_bits);
    dcroxide_standalone::check_proof_of_work(&pow_hash, header.bits, &pow_limit)
        .map_err(|e| SyncError::Rule(e.to_string()))?;
    Ok(pow_era)
}

/// Builds a [`HeaderMeta`] from a validated Decred [`BlockHeader`] and cumulative `chain_work`.
pub fn header_meta_from_wire(
    hdr: &BlockHeader,
    network: DcrNetwork,
    chain_work: [u8; 32],
) -> HeaderMeta {
    let hash = hdr.block_hash();
    HeaderMeta {
        hash: *hash.as_bytes(),
        prev_hash: *hdr.prev_block.as_bytes(),
        merkle_root: *hdr.merkle_root.as_bytes(),
        stake_root: *hdr.stake_root.as_bytes(),
        version: hdr.version,
        height: hdr.height,
        size: hdr.size,
        time: hdr.timestamp,
        bits: hdr.bits,
        sbits: hdr.sbits,
        pool_size: hdr.pool_size,
        voters: hdr.voters,
        fresh_stake: hdr.fresh_stake,
        revocations: hdr.revocations,
        vote_bits: hdr.vote_bits,
        stake_version: hdr.stake_version,
        pow_era: PowEra::for_height(network, hdr.height),
        chain_work,
    }
}

/// Ensures height `0` (the canonical genesis header) is present in `headers_by_height`.
pub fn ensure_genesis_header(store: &ChainStore) -> Result<()> {
    if store.get_header(0)?.is_some() {
        return Ok(());
    }
    let network = store.network();
    let hdr = &network.params().genesis_block.header;
    let work = block_work_from_bits(hdr.bits);
    let meta = header_meta_from_wire(hdr, network, work);
    store.put_headers_batch(&[(0, meta)])?;
    Ok(())
}

/// Outcome of a `sync_headers_from_peer` run.
#[derive(Debug, Default)]
pub struct HeaderSyncReport {
    /// Total new headers accepted and persisted.
    pub headers_added: u32,
    /// Resulting header tip height.
    pub tip_height: u32,
    /// Additional clearnet peer addresses harvested from `addr`/`addrv2` frames.
    pub discovered_peers: Vec<SocketAddr>,
}

/// Pulls headers from `peer` via `getheaders` until the peer is caught up, `max_headers`
/// is reached (when `Some`), or `shutdown` triggers.
pub async fn sync_headers_from_peer(
    store: &ChainStore,
    peer: &mut PeerConnection,
    max_headers: Option<u32>,
    shutdown: &watch::Receiver<bool>,
) -> Result<HeaderSyncReport> {
    ensure_genesis_header(store)?;
    let network = store.network();
    let mut report = HeaderSyncReport {
        tip_height: store.chain_summary()?.header_height.unwrap_or(0),
        ..Default::default()
    };

    // Pipeline `getaddr` once so we harvest additional clearnet peers for parallel block downloads.
    let _ = peer.send(&Message::GetAddr).await;

    loop {
        if *shutdown.borrow() {
            break;
        }
        if let Some(cap) = max_headers
            && report.headers_added >= cap
        {
            break;
        }

        let locator = store.build_header_locator()?;
        let get_headers = Message::GetHeaders(MsgGetHeaders(BlockLocator {
            protocol_version: peer.negotiated_pver(),
            block_locator_hashes: locator,
            hash_stop: Hash::ZERO,
        }));
        peer.send(&get_headers).await?;

        let deadline = Instant::now() + HEADER_REPLY_DEADLINE;
        let mut non_matching_frames = 0usize;
        let mut stop_rx = shutdown.clone();
        let batch = loop {
            if *stop_rx.borrow_and_update() {
                return Ok(report);
            }
            let Some(remaining) = deadline.checked_duration_since(Instant::now()) else {
                return Err(SyncError::Protocol(
                    "timed out waiting for headers reply".into(),
                ));
            };
            let msg = tokio::select! {
                biased;
                () = crate::wait_for_shutdown(&mut stop_rx) => return Ok(report),
                res = tokio::time::timeout(remaining, peer.recv_raw()) => {
                    res.map_err(|_| SyncError::Protocol("timed out waiting for headers reply".into()))??
                }
            };
            match msg {
                Message::Headers(h) => break h.headers,
                other => {
                    non_matching_frames += 1;
                    if non_matching_frames > MAX_NON_MATCHING_FRAMES {
                        return Err(SyncError::Protocol(
                            "peer sent too many non-headers frames while waiting for headers"
                                .into(),
                        ));
                    }
                    match other {
                        Message::Addr(addrs) => {
                            for a in addrs.addr_list {
                                if report.discovered_peers.len() >= MAX_DISCOVERED_PEERS {
                                    break;
                                }
                                if let Some(sock) = net_addr_to_socket(&a)
                                    && is_routable_clearnet(sock.ip())
                                {
                                    report.discovered_peers.push(sock);
                                }
                            }
                        }
                        Message::AddrV2(addrs) => {
                            for a in addrs.addr_list {
                                if report.discovered_peers.len() >= MAX_DISCOVERED_PEERS {
                                    break;
                                }
                                if a.port == 0 {
                                    continue;
                                }
                                let sock = match a.addr_type {
                                    NetAddressType::IPV4 if a.encoded_addr.len() == 4 => {
                                        let ip = Ipv4Addr::new(
                                            a.encoded_addr[0],
                                            a.encoded_addr[1],
                                            a.encoded_addr[2],
                                            a.encoded_addr[3],
                                        );
                                        is_routable_clearnet(IpAddr::V4(ip))
                                            .then_some(SocketAddr::new(IpAddr::V4(ip), a.port))
                                    }
                                    NetAddressType::IPV6 if a.encoded_addr.len() == 16 => {
                                        let mut octets = [0u8; 16];
                                        octets.copy_from_slice(&a.encoded_addr);
                                        let ip = Ipv6Addr::from(octets);
                                        is_routable_clearnet(IpAddr::V6(ip))
                                            .then_some(SocketAddr::new(IpAddr::V6(ip), a.port))
                                    }
                                    _ => None,
                                };
                                if let Some(s) = sock {
                                    report.discovered_peers.push(s);
                                }
                            }
                        }
                        Message::GetData(gd) => {
                            if !gd.inv_list.is_empty() {
                                peer.send(&Message::NotFound(MsgNotFound {
                                    inv_list: gd.inv_list,
                                }))
                                .await?;
                            }
                        }
                        ctrl => {
                            let _ = peer.answer_peer_query(&ctrl).await?;
                        }
                    }
                }
            }
        };

        if batch.is_empty() {
            break;
        }

        let first_prev = batch[0].prev_block;
        let Some(anchor_height) = store.get_header_height_by_hash(&first_prev)? else {
            return Err(SyncError::Protocol(format!(
                "received disconnected headers starting from unknown parent {first_prev}"
            )));
        };
        let anchor = store.get_header(anchor_height)?.ok_or_else(|| {
            SyncError::Protocol(format!("missing anchor header at height {anchor_height}"))
        })?;

        let summary = store.chain_summary()?;
        let current_tip_height = summary.header_height.unwrap_or(0);
        if anchor_height < current_tip_height
            && let Some(cp_h) = highest_checkpoint_at_or_below(network, current_tip_height)
            && anchor_height < cp_h
        {
            return Err(SyncError::Protocol(format!(
                "rejecting header fork at height {anchor_height} below reached checkpoint {cp_h}"
            )));
        }
        let current_tip_work = store
            .get_header(current_tip_height)?
            .map_or([0u8; 32], |h| h.chain_work);

        let mut prev_hash = first_prev;
        let mut work = anchor.chain_work;
        let mut to_store: Vec<(u32, HeaderMeta)> = Vec::with_capacity(batch.len());

        for (i, hdr) in batch.iter().enumerate() {
            if hdr.prev_block != prev_hash {
                return Err(SyncError::Protocol(format!(
                    "non-contiguous header batch at offset {i}"
                )));
            }
            let height = anchor_height.saturating_add(1 + i as u32);
            let hash = hdr.block_hash();

            verify_checkpoint(network, height, hash)?;
            let _ = verify_header_pow(hdr, height, network)?;

            work = add_u256_be(work, block_work_from_bits(hdr.bits));
            to_store.push((height, header_meta_from_wire(hdr, network, work)));
            prev_hash = hash;

            if let Some(cap) = max_headers
                && report.headers_added + to_store.len() as u32 >= cap
            {
                break;
            }
        }

        if to_store.is_empty() {
            break;
        }

        let new_tip_height = to_store.last().map_or(anchor_height, |(h, _)| *h);
        if anchor_height < current_tip_height {
            if work <= current_tip_work {
                warn!(
                    "ignoring shorter/equal header fork ending at height {new_tip_height} (current tip {current_tip_height})"
                );
                break;
            }
            if let Some(indexed_h) = summary.indexed_height
                && indexed_h.saturating_sub(anchor_height) > dcrdata_db::MAX_UNDO_DEPTH
            {
                return Err(SyncError::Protocol(format!(
                    "rejecting header fork at height {anchor_height}: rollback from indexed height {indexed_h} exceeds MAX_UNDO_DEPTH ({})",
                    dcrdata_db::MAX_UNDO_DEPTH
                )));
            }
            let removed = store.truncate_headers_above(anchor_height)?;
            warn!(
                "switching header chain at common ancestor {anchor_height} (truncated {removed} stale headers)"
            );
        }

        let added = to_store.len() as u32;
        store.put_headers_batch(&to_store)?;
        report.headers_added = report.headers_added.saturating_add(added);
        report.tip_height = new_tip_height;

        if report.tip_height.is_multiple_of(20_000)
            || (batch.len() as u64) < MAX_BLOCK_HEADERS_PER_MSG
        {
            info!("synced headers to height {} (+{added})", report.tip_height);
        }

        if (batch.len() as u64) < MAX_BLOCK_HEADERS_PER_MSG {
            break;
        }
    }

    Ok(report)
}
