//! Embedded pure-Rust Tor client (`arti-client`) for probing `.onion` peers
//! without an external `tor` daemon.

use std::io;
use std::path::{Path, PathBuf};
use std::sync::Arc;
use std::time::Duration;

use arti_client::config::TorClientConfigBuilder;
use arti_client::{DataStream, TorClient};
use tokio::sync::watch;
use tor_rtcompat::PreferredRuntime;
use tracing::{info, warn};

#[derive(Clone)]
enum ArtiState {
    Idle,
    Bootstrapping,
    Ready(Arc<TorClient<PreferredRuntime>>),
    Failed(String),
}

struct ArtiInner {
    base_dir: PathBuf,
    config: arti_client::TorClientConfig,
    state_tx: watch::Sender<ArtiState>,
    state_rx: watch::Receiver<ArtiState>,
}

/// Asynchronous, lazily-bootstrapped embedded Arti Tor client.
///
/// Bootstrapping runs in the background so HTTP serving and clearnet crawling
/// start immediately. If bootstrap fails transiently, the next crawl cycle
/// retries automatically.
#[derive(Clone)]
pub struct ArtiDialer {
    inner: Arc<ArtiInner>,
}

impl ArtiDialer {
    /// Prepares private state/cache directories under `base_dir` and validates
    /// the Arti client configuration without blocking on network bootstrap.
    pub fn new(base_dir: PathBuf) -> Result<Self, String> {
        let _ = rustls::crypto::aws_lc_rs::default_provider().install_default();

        let state_dir = base_dir.join("state");
        let cache_dir = base_dir.join("cache");
        create_private_dir(&base_dir)?;
        create_private_dir(&state_dir)?;
        create_private_dir(&cache_dir)?;

        let config = TorClientConfigBuilder::from_directories(&state_dir, &cache_dir)
            .build()
            .map_err(|e| format!("failed building Arti TorClientConfig: {e}"))?;

        let (state_tx, state_rx) = watch::channel(ArtiState::Idle);
        Ok(Self {
            inner: Arc::new(ArtiInner {
                base_dir,
                config,
                state_tx,
                state_rx,
            }),
        })
    }

    /// Triggers background Tor bootstrap if not already running or ready.
    ///
    /// Must be called from within a Tokio runtime.
    pub fn ensure_bootstrapping(&self) {
        let should_spawn = self.inner.state_tx.send_if_modified(|state| {
            if matches!(state, ArtiState::Idle | ArtiState::Failed(_)) {
                *state = ArtiState::Bootstrapping;
                true
            } else {
                false
            }
        });
        if !should_spawn {
            return;
        }

        let inner = Arc::clone(&self.inner);
        tokio::spawn(async move {
            info!(
                "bootstrapping embedded Arti Tor client in {}",
                inner.base_dir.display()
            );
            match TorClient::create_bootstrapped(inner.config.clone()).await {
                Ok(client) => {
                    info!("embedded Arti Tor client ready for .onion probing");
                    let _ = inner.state_tx.send(ArtiState::Ready(client));
                }
                Err(e) => {
                    warn!("embedded Arti Tor bootstrap failed (will retry next crawl cycle): {e}");
                    let _ = inner.state_tx.send(ArtiState::Failed(e.to_string()));
                }
            }
        });
    }

    /// Connects to `(host, port)` over Tor and returns an isolated [`DataStream`]
    /// directly compatible with `dcrdata_sync::PeerConnection::connect_stream`.
    pub async fn connect(
        &self,
        host: &str,
        port: u16,
        timeout: Duration,
    ) -> io::Result<DataStream> {
        self.ensure_bootstrapping();
        tokio::time::timeout(timeout, async move {
            let mut rx = self.inner.state_rx.clone();
            let state = rx
                .wait_for(|s| !matches!(s, ArtiState::Idle | ArtiState::Bootstrapping))
                .await
                .map_err(|_| io::Error::other("Arti state channel closed"))?
                .clone();

            let client = match state {
                ArtiState::Ready(c) => c,
                ArtiState::Failed(msg) => {
                    return Err(io::Error::other(format!("Arti bootstrap failed: {msg}")));
                }
                ArtiState::Idle | ArtiState::Bootstrapping => {
                    return Err(io::Error::other("Arti client not ready"));
                }
            };

            let isolated = client.isolated_client();
            isolated
                .connect((host, port))
                .await
                .map_err(|e| io::Error::new(io::ErrorKind::ConnectionRefused, e.to_string()))
        })
        .await
        .map_err(|_| io::Error::new(io::ErrorKind::TimedOut, "Arti Tor connect timed out"))?
    }
}

/// Creates `path` (and missing parents) and restricts `path` to `0700` on Unix
/// so Arti's `fs-mistrust` permission checks pass cleanly.
fn create_private_dir(path: &Path) -> Result<(), String> {
    std::fs::create_dir_all(path)
        .map_err(|e| format!("failed creating Arti directory {}: {e}", path.display()))?;
    #[cfg(unix)]
    {
        use std::os::unix::fs::PermissionsExt;
        std::fs::set_permissions(path, std::fs::Permissions::from_mode(0o700)).map_err(|e| {
            format!(
                "failed setting 0700 permissions on Arti directory {}: {e}",
                path.display()
            )
        })?;
    }
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn dialer_new_creates_private_state_and_cache_dirs() {
        let tmp = tempfile::tempdir().unwrap();
        let base = tmp.path().join("arti");
        let _dialer = ArtiDialer::new(base.clone()).expect("ArtiDialer::new should succeed");
        assert!(base.join("state").is_dir());
        assert!(base.join("cache").is_dir());

        #[cfg(unix)]
        {
            use std::os::unix::fs::PermissionsExt;
            for dir in [&base, &base.join("state"), &base.join("cache")] {
                let mode = std::fs::metadata(dir).unwrap().permissions().mode() & 0o777;
                assert_eq!(mode, 0o700, "expected 0700 on {}", dir.display());
            }
        }
    }
}
