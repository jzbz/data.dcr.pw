//! Decred network selection, cached chain parameters, and historical consensus
//! activation heights.

use std::fmt;
use std::str::FromStr;
use std::sync::OnceLock;

use dcroxide_chaincfg::{
    Params, VOTE_ID_AUTO_REVOCATIONS, VOTE_ID_BLAKE3_POW, VOTE_ID_CHANGE_SUBSIDY_SPLIT,
    VOTE_ID_CHANGE_SUBSIDY_SPLIT_R2, VOTE_ID_EXPLICIT_VERSION_UPGRADES, VOTE_ID_FIX_LN_SEQ_LOCKS,
    VOTE_ID_HEADER_COMMITMENTS, VOTE_ID_LN_FEATURES, VOTE_ID_LN_SUPPORT,
    VOTE_ID_MAX_TREASURY_SPEND, VOTE_ID_REVERT_TREASURY_POLICY, VOTE_ID_SDIFF_ALGORITHM,
    VOTE_ID_TREASURY, mainnet_params, regnet_params, simnet_params, testnet3_params,
};
use dcroxide_standalone::SubsidySplitVariant;
use dcroxide_wire::CurrencyNet;
use serde::{Deserialize, Serialize};

/// Supported Decred networks.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash, Serialize, Deserialize)]
pub enum DcrNetwork {
    /// Decred main network (`mainnet`).
    Mainnet,
    /// Decred public test network v3 (`testnet3`).
    Testnet3,
    /// Decred local simulation network (`simnet`).
    Simnet,
    /// Decred local regression test network (`regnet`).
    Regnet,
}

impl DcrNetwork {
    /// Returns cached static chain parameters for this network.
    pub fn params(self) -> &'static Params {
        match self {
            Self::Mainnet => {
                static PARAMS: OnceLock<Params> = OnceLock::new();
                PARAMS.get_or_init(mainnet_params)
            }
            Self::Testnet3 => {
                static PARAMS: OnceLock<Params> = OnceLock::new();
                PARAMS.get_or_init(testnet3_params)
            }
            Self::Simnet => {
                static PARAMS: OnceLock<Params> = OnceLock::new();
                PARAMS.get_or_init(simnet_params)
            }
            Self::Regnet => {
                static PARAMS: OnceLock<Params> = OnceLock::new();
                PARAMS.get_or_init(regnet_params)
            }
        }
    }

    /// Returns the 4-byte wire protocol magic value (`CurrencyNet`).
    #[inline]
    pub fn currency_net(self) -> CurrencyNet {
        self.params().net
    }

    /// Returns the default P2P TCP port (`9108` mainnet, `19108` testnet3, etc.).
    #[inline]
    pub fn default_p2p_port(self) -> u16 {
        self.params().default_port.parse().unwrap_or(9108)
    }

    /// Short CLI/API identifier (`main`, `testnet3`, `simnet`, `regnet`).
    #[inline]
    pub const fn id(self) -> &'static str {
        self.network_id()
    }

    /// Short CLI/API identifier (`main`, `testnet3`, `simnet`, `regnet`).
    #[inline]
    pub const fn network_id(self) -> &'static str {
        match self {
            Self::Mainnet => "main",
            Self::Testnet3 => "testnet3",
            Self::Simnet => "simnet",
            Self::Regnet => "regnet",
        }
    }

    /// Human-readable display label (`Mainnet`, `Testnet3`, `Simnet`, `Regnet`).
    #[inline]
    pub const fn display_name(self) -> &'static str {
        match self {
            Self::Mainnet => "Mainnet",
            Self::Testnet3 => "Testnet3",
            Self::Simnet => "Simnet",
            Self::Regnet => "Regnet",
        }
    }

    /// Returns whether DCP-0005 (`headercommitments`, combined regular+stake merkle root)
    /// is active at `height`.
    #[inline]
    pub const fn is_dcp0005_active(self, height: u32) -> bool {
        match self {
            Self::Mainnet => height >= 431_488,
            Self::Testnet3 => height >= 323_328,
            Self::Simnet => height >= 1,
            Self::Regnet => false,
        }
    }

    /// Returns whether DCP-0006 (`treasury`, decentralized treasury) is active at `height`.
    #[inline]
    pub const fn is_treasury_active(self, height: u32) -> bool {
        match self {
            Self::Mainnet => height >= 552_448,
            Self::Testnet3 => height >= 560_208,
            Self::Simnet => height >= 1,
            Self::Regnet => false,
        }
    }

    /// Returns whether DCP-0011 (`blake3pow`, BLAKE3 PoW + ASERT) is active at `height`.
    #[inline]
    pub const fn is_blake3_pow_active(self, height: u32) -> bool {
        match self {
            Self::Mainnet => height >= 794_368,
            Self::Testnet3 => height >= 1_170_048,
            Self::Simnet => height >= 1,
            Self::Regnet => false,
        }
    }

    /// Returns the consensus subsidy split variant active at `height`.
    #[inline]
    pub const fn subsidy_split_variant(self, height: u32) -> SubsidySplitVariant {
        match self {
            Self::Mainnet => {
                if height >= 794_368 {
                    SubsidySplitVariant::Dcp0012
                } else if height >= 657_280 {
                    SubsidySplitVariant::Dcp0010
                } else {
                    SubsidySplitVariant::Original
                }
            }
            Self::Testnet3 => {
                if height >= 1_170_048 {
                    SubsidySplitVariant::Dcp0012
                } else if height >= 877_728 {
                    SubsidySplitVariant::Dcp0010
                } else {
                    SubsidySplitVariant::Original
                }
            }
            Self::Simnet => {
                if height >= 1 {
                    SubsidySplitVariant::Dcp0012
                } else {
                    SubsidySplitVariant::Original
                }
            }
            Self::Regnet => SubsidySplitVariant::Original,
        }
    }

    /// Returns the known historical activation block height (`anchor_height + 1`)
    /// for a consensus agenda ID on this network, if historically activated.
    pub fn historical_agenda_activation(self, agenda_id: &str) -> Option<u32> {
        match self {
            Self::Mainnet => match agenda_id {
                VOTE_ID_SDIFF_ALGORITHM | VOTE_ID_LN_SUPPORT => Some(149_248),
                VOTE_ID_LN_FEATURES => Some(189_568),
                VOTE_ID_FIX_LN_SEQ_LOCKS => Some(342_784),
                VOTE_ID_HEADER_COMMITMENTS => Some(431_488),
                VOTE_ID_TREASURY => Some(552_448),
                VOTE_ID_REVERT_TREASURY_POLICY
                | VOTE_ID_EXPLICIT_VERSION_UPGRADES
                | VOTE_ID_AUTO_REVOCATIONS
                | VOTE_ID_CHANGE_SUBSIDY_SPLIT => Some(657_280),
                VOTE_ID_BLAKE3_POW | VOTE_ID_CHANGE_SUBSIDY_SPLIT_R2 => Some(794_368),
                VOTE_ID_MAX_TREASURY_SPEND => Some(1_052_416),
                _ => None,
            },
            Self::Testnet3 => match agenda_id {
                VOTE_ID_FIX_LN_SEQ_LOCKS => Some(136_848),
                VOTE_ID_HEADER_COMMITMENTS => Some(323_328),
                VOTE_ID_TREASURY => Some(560_208),
                VOTE_ID_REVERT_TREASURY_POLICY
                | VOTE_ID_EXPLICIT_VERSION_UPGRADES
                | VOTE_ID_AUTO_REVOCATIONS => Some(867_648),
                VOTE_ID_CHANGE_SUBSIDY_SPLIT => Some(877_728),
                VOTE_ID_BLAKE3_POW | VOTE_ID_CHANGE_SUBSIDY_SPLIT_R2 => Some(1_170_048),
                _ => None,
            },
            Self::Simnet | Self::Regnet => None,
        }
    }
}

impl fmt::Display for DcrNetwork {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str(self.network_id())
    }
}

impl FromStr for DcrNetwork {
    type Err = String;

    fn from_str(s: &str) -> Result<Self, Self::Err> {
        match s.trim().to_ascii_lowercase().as_str() {
            "main" | "mainnet" => Ok(Self::Mainnet),
            "test" | "testnet" | "testnet3" => Ok(Self::Testnet3),
            "sim" | "simnet" => Ok(Self::Simnet),
            "reg" | "regnet" | "regtest" => Ok(Self::Regnet),
            other => Err(format!(
                "unknown Decred network '{other}' (expected main, test, sim, or reg)"
            )),
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn regnet_uses_pre_activation_consensus_defaults() {
        assert!(!DcrNetwork::Regnet.is_dcp0005_active(1));
        assert!(!DcrNetwork::Regnet.is_treasury_active(1));
        assert!(!DcrNetwork::Regnet.is_blake3_pow_active(1));
        assert_eq!(
            DcrNetwork::Regnet.subsidy_split_variant(1),
            SubsidySplitVariant::Original
        );

        assert!(DcrNetwork::Simnet.is_dcp0005_active(1));
        assert!(DcrNetwork::Simnet.is_treasury_active(1));
        assert!(DcrNetwork::Simnet.is_blake3_pow_active(1));
        assert_eq!(
            DcrNetwork::Simnet.subsidy_split_variant(1),
            SubsidySplitVariant::Dcp0012
        );
    }
}
