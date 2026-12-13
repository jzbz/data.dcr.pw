//! IP routability filtering, canonical node endpoint keys, and Tor v3 `.onion` encoding.

use std::net::{IpAddr, Ipv4Addr, Ipv6Addr};

use sha3::{Digest, Sha3_256};

/// Returns `true` if `ip` is globally routable on the public Internet (rejecting loopback,
/// RFC1918 private ranges, link-local, CGNAT, documentation, ULA, and multicast addresses).
pub fn is_routable_ip(ip: IpAddr) -> bool {
    match ip {
        IpAddr::V4(v4) => is_routable_v4(v4),
        IpAddr::V6(v6) => {
            if let Some(mapped) = v6.to_ipv4_mapped() {
                return is_routable_v4(mapped);
            }
            is_routable_v6(v6)
        }
    }
}

fn is_routable_v4(ip: Ipv4Addr) -> bool {
    let o = ip.octets();
    if ip.is_private()
        || ip.is_loopback()
        || ip.is_link_local()
        || ip.is_broadcast()
        || ip.is_documentation()
        || ip.is_unspecified()
        || ip.is_multicast()
    {
        return false;
    }
    // 0.0.0.0/8 ("this network")
    if o[0] == 0 {
        return false;
    }
    // 100.64.0.0/10 (RFC 6598 CGNAT)
    if o[0] == 100 && (o[1] & 0xc0) == 64 {
        return false;
    }
    // 192.0.0.0/24 (IETF protocol assignments) & 198.18.0.0/15 (benchmarking)
    if (o[0] == 192 && o[1] == 0 && o[2] == 0) || (o[0] == 198 && (o[1] & 0xfe) == 18) {
        return false;
    }
    // 240.0.0.0/4 (reserved)
    if o[0] >= 240 {
        return false;
    }
    true
}

fn is_routable_v6(ip: Ipv6Addr) -> bool {
    if ip.is_loopback() || ip.is_unspecified() || ip.is_multicast() {
        return false;
    }
    let seg = ip.segments();
    // Unique local (fc00::/7)
    if (seg[0] & 0xfe00) == 0xfc00 {
        return false;
    }
    // Link-local (fe80::/10)
    if (seg[0] & 0xffc0) == 0xfe80 {
        return false;
    }
    // Documentation (2001:db8::/32)
    if seg[0] == 0x2001 && seg[1] == 0x0db8 {
        return false;
    }
    true
}

/// Formats a canonical endpoint key (`1.2.3.4:9108`, `[2001:db8::1]:9108`, or `host.onion:9108`).
pub fn canonical_key(host: &str, port: u16) -> String {
    if host.contains(':') && !host.starts_with('[') {
        format!("[{host}]:{port}")
    } else {
        format!("{host}:{port}")
    }
}

/// Encodes a 32-byte Ed25519 public key from `addrv2` (`NetAddressType::TOR_V3`) into
/// a canonical 62-character lowercase Tor v3 hostname (`<56 base32 chars>.onion`).
///
/// Follows Tor `rend-spec-v3` §6:
/// `CHECKSUM = SHA3_256(".onion checksum" || PUBKEY || VERSION)[..2]`
/// `ONION = base32_lower(PUBKEY || CHECKSUM || 0x03) + ".onion"`.
pub fn encode_tor_v3_hostname(pubkey: &[u8]) -> Option<String> {
    const VERSION: u8 = 0x03;
    const BASE32_ALPHABET: &[u8; 32] = b"abcdefghijklmnopqrstuvwxyz234567";

    if pubkey.len() != 32 || pubkey.iter().all(|&b| b == 0) {
        return None;
    }

    let mut hasher = Sha3_256::new();
    hasher.update(b".onion checksum");
    hasher.update(pubkey);
    hasher.update([VERSION]);
    let digest = hasher.finalize();

    let mut raw = [0u8; 35];
    raw[..32].copy_from_slice(pubkey);
    raw[32] = digest[0];
    raw[33] = digest[1];
    raw[34] = VERSION;

    // 35 bytes = 280 bits = exactly 56 5-bit base32 symbols (no padding).
    let mut out = String::with_capacity(62);
    for chunk in raw.as_chunks::<5>().0 {
        let b0 = chunk[0];
        let b1 = chunk[1];
        let b2 = chunk[2];
        let b3 = chunk[3];
        let b4 = chunk[4];
        let idxs = [
            b0 >> 3,
            ((b0 & 0x07) << 2) | (b1 >> 6),
            (b1 >> 1) & 0x1f,
            ((b1 & 0x01) << 4) | (b2 >> 4),
            ((b2 & 0x0f) << 1) | (b3 >> 7),
            (b3 >> 2) & 0x1f,
            ((b3 & 0x03) << 3) | (b4 >> 5),
            b4 & 0x1f,
        ];
        for idx in idxs {
            out.push(char::from(BASE32_ALPHABET[usize::from(idx)]));
        }
    }
    out.push_str(".onion");
    Some(out)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn routability_filters_private_and_allows_public() {
        assert!(!is_routable_ip(IpAddr::V4(Ipv4Addr::LOCALHOST)));
        assert!(!is_routable_ip(IpAddr::V4(Ipv4Addr::new(10, 0, 0, 1))));
        assert!(!is_routable_ip(IpAddr::V4(Ipv4Addr::new(100, 64, 0, 1))));
        assert!(!is_routable_ip(IpAddr::V4(Ipv4Addr::new(192, 168, 1, 1))));
        assert!(is_routable_ip(IpAddr::V4(Ipv4Addr::new(95, 179, 153, 189))));

        assert!(!is_routable_ip(IpAddr::V6(Ipv6Addr::LOCALHOST)));
        assert!(!is_routable_ip(IpAddr::V6(Ipv6Addr::new(
            0xfe80, 0, 0, 0, 0, 0, 0, 1
        ))));
        assert!(!is_routable_ip(IpAddr::V6(Ipv6Addr::new(
            0x2001, 0x0db8, 0, 0, 0, 0, 0, 1
        ))));
        assert!(is_routable_ip(IpAddr::V6(Ipv6Addr::new(
            0x2606, 0x4700, 0, 0, 0, 0, 0, 1
        ))));
    }

    #[test]
    fn tor_v3_hostname_encoding_matches_spec() {
        assert!(encode_tor_v3_hostname(&[0u8; 32]).is_none());
        assert!(encode_tor_v3_hostname(&[1u8; 31]).is_none());
        // BIP-155 / Tor v3 well-known test vector (pubkey = 0x00..0x1f -> 56 chars + ".onion").
        let pk: [u8; 32] = std::array::from_fn(|i| i as u8);
        let host = encode_tor_v3_hostname(&pk).unwrap();
        assert_eq!(host.len(), 62);
        assert!(host.strip_suffix(".onion").is_some());
        assert!(host.ends_with("d.onion")); // version 0x03 -> low 5 bits = 3 -> 'd'
    }
}
