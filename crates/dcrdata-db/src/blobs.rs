//! Append-only LZ4-compressed flat block segment store (`blocks/blkNNNNN.dat`).
//!
//! Keeping raw serialized blocks outside `chain.redb` avoids copy-on-write page
//! bloat during IBD and keeps the indexed B-trees hot in RAM while still
//! providing sub-millisecond random access to any historical block or tx.

use std::collections::{BTreeSet, HashMap};
use std::fs::{self, File, OpenOptions};
use std::io::{Read, Seek, SeekFrom, Write};
use std::path::{Path, PathBuf};
#[cfg(test)]
use std::sync::atomic::{AtomicUsize, Ordering};
use std::sync::{Arc, Mutex};

use dcroxide_wire::{BlockHeader, MsgBlock};

use crate::error::{DbError, Result};
use crate::types::BlockBlobPtr;

/// Target maximum byte size per segment file (128 MiB).
const MAX_SEGMENT_BYTES: u64 = 128 * 1024 * 1024;

/// Maximum number of decoded [`MsgBlock`]s retained in the in-memory LRU cache.
const DEFAULT_BLOCK_CACHE_ENTRIES: usize = 64;

/// Maximum cumulative uncompressed block bytes retained in the in-memory LRU cache (32 MiB).
const DEFAULT_BLOCK_CACHE_BYTES: usize = 32 * 1024 * 1024;

/// Decred serialized block header length in bytes.
const BLOCK_HEADER_BYTES: usize = 180;

/// Framing codec tag for uncompressed bytes.
const CODEC_RAW: u8 = 0;

/// Framing codec tag for LZ4 block compression.
const CODEC_LZ4: u8 = 1;

/// 5-byte on-disk record header: `[codec: u8, payload_len: u32 LE]`.
const RECORD_HEADER_BYTES: usize = 5;

struct WriterState {
    file_id: u32,
    file: File,
    offset: u64,
}

#[derive(Default)]
struct DecodedBlockCache {
    entries: HashMap<BlockBlobPtr, (u64, Arc<MsgBlock>)>,
    lru: BTreeSet<(u64, BlockBlobPtr)>,
    next_seq: u64,
    total_raw_bytes: usize,
    max_entries: usize,
    max_bytes: usize,
}

impl DecodedBlockCache {
    fn new(max_entries: usize, max_bytes: usize) -> Self {
        Self {
            entries: HashMap::new(),
            lru: BTreeSet::new(),
            next_seq: 0,
            total_raw_bytes: 0,
            max_entries,
            max_bytes,
        }
    }

    fn get(&mut self, ptr: BlockBlobPtr) -> Option<Arc<MsgBlock>> {
        let entry = self.entries.get_mut(&ptr)?;
        self.lru.remove(&(entry.0, ptr));
        self.next_seq = self.next_seq.wrapping_add(1);
        entry.0 = self.next_seq;
        self.lru.insert((entry.0, ptr));
        Some(Arc::clone(&entry.1))
    }

    fn insert(&mut self, ptr: BlockBlobPtr, block: Arc<MsgBlock>) {
        let raw_len = ptr.raw_len as usize;
        if self.max_entries == 0 || raw_len > self.max_bytes {
            return;
        }
        if let Some((old_seq, _)) = self.entries.remove(&ptr) {
            self.lru.remove(&(old_seq, ptr));
            self.total_raw_bytes = self.total_raw_bytes.saturating_sub(raw_len);
        }
        while self.entries.len() >= self.max_entries
            || self.total_raw_bytes.saturating_add(raw_len) > self.max_bytes
        {
            let Some((_, oldest)) = self.lru.pop_first() else {
                break;
            };
            if self.entries.remove(&oldest).is_some() {
                self.total_raw_bytes = self.total_raw_bytes.saturating_sub(oldest.raw_len as usize);
            }
        }
        self.next_seq = self.next_seq.wrapping_add(1);
        let seq = self.next_seq;
        self.entries.insert(ptr, (seq, block));
        self.lru.insert((seq, ptr));
        self.total_raw_bytes = self.total_raw_bytes.saturating_add(raw_len);
    }
}

/// Append-only LZ4-compressed raw block storage directory.
pub struct BlockBlobStore {
    dir: PathBuf,
    writer: Mutex<WriterState>,
    cache: Mutex<DecodedBlockCache>,
    #[cfg(test)]
    decode_misses: AtomicUsize,
}

impl BlockBlobStore {
    /// Opens or creates the block segment store under `dir`.
    pub fn open(dir: impl AsRef<Path>) -> Result<Self> {
        let dir = dir.as_ref().to_path_buf();
        fs::create_dir_all(&dir)?;

        let mut max_id: Option<u32> = None;
        for entry in fs::read_dir(&dir)? {
            let entry = entry?;
            let name = entry.file_name();
            if let Some(s) = name.to_str()
                && let Some(num) = s.strip_prefix("blk").and_then(|r| r.strip_suffix(".dat"))
                && let Ok(id) = num.parse::<u32>()
            {
                max_id = Some(max_id.map_or(id, |cur| cur.max(id)));
            }
        }

        let file_id = max_id.unwrap_or(0);
        let path = segment_path(&dir, file_id);
        let mut file = OpenOptions::new()
            .create(true)
            .read(true)
            .write(true)
            .truncate(false)
            .open(&path)?;
        let offset = file.seek(SeekFrom::End(0))?;

        Ok(Self {
            dir,
            writer: Mutex::new(WriterState {
                file_id,
                file,
                offset,
            }),
            cache: Mutex::new(DecodedBlockCache::new(
                DEFAULT_BLOCK_CACHE_ENTRIES,
                DEFAULT_BLOCK_CACHE_BYTES,
            )),
            #[cfg(test)]
            decode_misses: AtomicUsize::new(0),
        })
    }

    /// Appends a serialized [`MsgBlock`] to the active segment file, compressing with
    /// pure-Rust LZ4 whenever compression shrinks the payload, and returns its [`BlockBlobPtr`].
    pub fn append_block(&self, block: &MsgBlock) -> Result<BlockBlobPtr> {
        let raw = block.serialize();
        self.append_raw_bytes(&raw)
    }

    /// Appends raw block bytes and returns the resulting [`BlockBlobPtr`].
    pub fn append_raw_bytes(&self, raw: &[u8]) -> Result<BlockBlobPtr> {
        let compressed = lz4_flex::block::compress(raw);
        let (codec, payload): (u8, &[u8]) = if compressed.len() < raw.len() {
            (CODEC_LZ4, &compressed)
        } else {
            (CODEC_RAW, raw)
        };

        let payload_len = u32::try_from(payload.len())
            .map_err(|_| DbError::Invariant("block payload exceeds 4 GiB".into()))?;
        let raw_len = u32::try_from(raw.len())
            .map_err(|_| DbError::Invariant("raw block exceeds 4 GiB".into()))?;

        let mut guard = self
            .writer
            .lock()
            .map_err(|_| DbError::Invariant("block blob writer mutex poisoned".into()))?;

        let record_total = (RECORD_HEADER_BYTES as u64) + u64::from(payload_len);
        if guard.offset > 0 && guard.offset + record_total > MAX_SEGMENT_BYTES {
            guard.file.sync_data()?;
            let next_id = guard.file_id + 1;
            let next_path = segment_path(&self.dir, next_id);
            let next_file = OpenOptions::new()
                .create(true)
                .read(true)
                .write(true)
                .truncate(false)
                .open(&next_path)?;
            guard.file_id = next_id;
            guard.file = next_file;
            guard.offset = 0;
        }

        let offset = guard.offset;
        let file_id = guard.file_id;
        let mut header = [0u8; RECORD_HEADER_BYTES];
        header[0] = codec;
        header[1..5].copy_from_slice(&payload_len.to_le_bytes());

        guard.file.seek(SeekFrom::Start(offset))?;
        if let Err(e) = guard
            .file
            .write_all(&header)
            .and_then(|()| guard.file.write_all(payload))
        {
            let _ = guard.file.seek(SeekFrom::Start(offset));
            let _ = guard.file.set_len(offset);
            return Err(e.into());
        }
        guard.offset += record_total;

        Ok(BlockBlobPtr {
            file_id,
            offset,
            compressed_len: payload_len,
            raw_len,
        })
    }

    /// Flushes and fsyncs the active segment file to disk (called before committing a `redb` batch).
    pub fn sync(&self) -> Result<()> {
        let mut guard = self
            .writer
            .lock()
            .map_err(|_| DbError::Invariant("block blob writer mutex poisoned".into()))?;
        guard.file.flush()?;
        guard.file.sync_data()?;
        Ok(())
    }

    /// Reads and decompresses the raw block bytes at `ptr`.
    pub fn read_raw_bytes(&self, ptr: BlockBlobPtr) -> Result<Vec<u8>> {
        let path = segment_path(&self.dir, ptr.file_id);
        let mut file = File::open(&path)?;
        file.seek(SeekFrom::Start(ptr.offset))?;

        let mut header = [0u8; RECORD_HEADER_BYTES];
        file.read_exact(&mut header)?;
        let codec = header[0];
        let stored_len = u32::from_le_bytes([header[1], header[2], header[3], header[4]]);
        if stored_len != ptr.compressed_len {
            return Err(DbError::Invariant(format!(
                "blob length mismatch at file {} offset {}: expected {}, got {}",
                ptr.file_id, ptr.offset, ptr.compressed_len, stored_len
            )));
        }

        let mut payload = vec![0u8; stored_len as usize];
        file.read_exact(&mut payload)?;

        match codec {
            CODEC_RAW => Ok(payload),
            CODEC_LZ4 => Ok(lz4_flex::block::decompress(&payload, ptr.raw_len as usize)?),
            other => Err(DbError::Invariant(format!("unknown blob codec {other}"))),
        }
    }

    /// Reads and returns the exact raw consensus-serialized [`MsgBlock`] bytes at `ptr`.
    pub fn read_raw_block_bytes(&self, ptr: BlockBlobPtr) -> Result<Vec<u8>> {
        self.read_raw_bytes(ptr)
    }

    /// Reads and decodes only the fixed 180-byte [`BlockHeader`] at `ptr`
    /// without parsing or allocating any transactions.
    pub fn read_block_header(&self, ptr: BlockBlobPtr) -> Result<BlockHeader> {
        if let Ok(mut cache) = self.cache.lock()
            && let Some(blk) = cache.get(ptr)
        {
            return Ok(blk.header);
        }
        let raw = self.read_raw_bytes(ptr)?;
        if raw.len() < BLOCK_HEADER_BYTES {
            return Err(DbError::Invariant(format!(
                "stored block blob shorter than 180-byte header: {} bytes",
                raw.len()
            )));
        }
        let (header, _) = BlockHeader::from_bytes(&raw[..BLOCK_HEADER_BYTES])?;
        Ok(header)
    }

    /// Reads and decodes a full consensus [`MsgBlock`] at `ptr`, reusing a
    /// bounded LRU cache keyed by the immutable [`BlockBlobPtr`].
    pub fn read_block_arc(&self, ptr: BlockBlobPtr) -> Result<Arc<MsgBlock>> {
        if let Ok(mut cache) = self.cache.lock()
            && let Some(blk) = cache.get(ptr)
        {
            return Ok(blk);
        }
        #[cfg(test)]
        self.decode_misses.fetch_add(1, Ordering::Relaxed);
        let raw = self.read_raw_bytes(ptr)?;
        let (block, consumed) = MsgBlock::from_bytes(&raw)?;
        if consumed != raw.len() {
            return Err(DbError::Invariant(format!(
                "trailing bytes in stored block blob: consumed {consumed} of {} bytes",
                raw.len()
            )));
        }
        let arc = Arc::new(block);
        if let Ok(mut cache) = self.cache.lock() {
            cache.insert(ptr, Arc::clone(&arc));
        }
        Ok(arc)
    }

    /// Reads and decodes a full consensus [`MsgBlock`] at `ptr`.
    pub fn read_block(&self, ptr: BlockBlobPtr) -> Result<MsgBlock> {
        Ok((*self.read_block_arc(ptr)?).clone())
    }

    /// Returns the number of full-block decode cache misses (test helper).
    #[cfg(test)]
    pub(crate) fn decode_misses(&self) -> usize {
        self.decode_misses.load(Ordering::Relaxed)
    }
}

fn segment_path(dir: &Path, file_id: u32) -> PathBuf {
    dir.join(format!("blk{file_id:05}.dat"))
}

#[cfg(test)]
mod tests {
    use tempfile::tempdir;

    use super::*;

    #[test]
    fn append_raw_bytes_recovers_after_partial_write_cursor_desync() {
        let dir = tempdir().unwrap();
        let store = BlockBlobStore::open(dir.path()).unwrap();

        let first = b"first committed block payload";
        let ptr1 = store.append_raw_bytes(first).unwrap();
        assert_eq!(store.read_raw_bytes(ptr1).unwrap(), first);

        {
            let mut guard = store.writer.lock().unwrap();
            let partial = [CODEC_RAW, 0xff, 0x00, 0x00, 0x00, b'b', b'a', b'd'];
            guard.file.write_all(&partial).unwrap();
        }

        let second = b"second block payload written after disk space recovered";
        let ptr2 = store.append_raw_bytes(second).unwrap();
        assert_eq!(
            store.read_raw_bytes(ptr2).unwrap(),
            second,
            "append_raw_bytes must write at guard.offset rather than a desynchronized OS cursor"
        );
        assert_eq!(store.read_raw_bytes(ptr1).unwrap(), first);
    }
}
