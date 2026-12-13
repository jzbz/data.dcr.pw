//! Error types for `dcrdata-sync`.

use thiserror::Error;

/// Errors returned by the P2P sync engine.
#[derive(Debug, Error)]
pub enum SyncError {
    /// Embedded database error.
    #[error("database error: {0}")]
    Db(#[from] dcrdata_db::DbError),
    /// Decred P2P wire codec error.
    #[error("wire error: {0}")]
    Wire(#[from] dcroxide_wire::WireError),
    /// Decred standalone consensus rule error (PoW / merkle / sanity).
    #[error("consensus rule error: {0}")]
    Rule(String),
    /// Underlying TCP/stream I/O error.
    #[error("I/O error: {0}")]
    Io(#[from] std::io::Error),
    /// Protocol or validation failure.
    #[error("protocol error: {0}")]
    Protocol(String),
    /// No reachable full-node peers found.
    #[error("no reachable full-node peers available")]
    NoPeers,
    /// Graceful shutdown requested.
    #[error("sync interrupted by shutdown")]
    Shutdown,
}

/// Convenience result alias for `dcrdata-sync`.
pub type Result<T> = std::result::Result<T, SyncError>;
