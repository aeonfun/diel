#!/usr/bin/env bash
# goplus-token.sh - keyless token-safety signal for sc-audit's on-chain mode.
# Queries the GoPlus token-security API (free, no key) for the deployed token at
# <chain-id> <address> and prints a compact JSON of only the flags that are set
# to a risky value, plus a few always-useful fields, on stdout. On any failure
# (not a token, chain unsupported, network, rate limit) it prints nothing to
# stdout, logs the reason to stderr, and exits 1 so the audit cleanly continues
# without the signal. Every flag is a LEAD to verify in source, never a finding.
#
# Reaches api.gopluslabs.io - that host must be on the egress allowlist when the
# run is confined. Usage: goplus-token.sh <evm-chain-id> <0x-address>
set -euo pipefail

cid="${1:?usage: goplus-token.sh <evm-chain-id> <0x-address>}"
addr="${2:?usage: goplus-token.sh <evm-chain-id> <0x-address>}"

url="https://api.gopluslabs.io/api/v1/token_security/${cid}?contract_addresses=${addr}"
resp="$(curl -fsS --retry 2 --retry-delay 2 --connect-timeout 15 "$url" 2>/dev/null)" || {
	echo "goplus: request failed for ${cid}:${addr}" >&2
	exit 1
}

printf '%s' "$resp" | python3 -I -c '
import sys, json
try:
    d = json.load(sys.stdin)
except Exception as e:
    print("goplus: bad json: %s" % e, file=sys.stderr); sys.exit(1)
if str(d.get("code")) != "1" or not d.get("result"):
    print("goplus: no result (code=%s msg=%s)" % (d.get("code"), d.get("message")), file=sys.stderr); sys.exit(1)
res = d["result"]
row = next(iter(res.values()), None)
if not isinstance(row, dict) or not row:
    print("goplus: empty row (address may not be a token)", file=sys.stderr); sys.exit(1)

# Boolean-ish flags that matter for an audit; "1" means the risky condition holds.
risky = [
    "is_honeypot", "cannot_buy", "cannot_sell_all", "transfer_pausable",
    "is_blacklisted", "is_whitelisted", "trading_cooldown", "is_mintable",
    "owner_change_balance", "hidden_owner", "can_take_back_ownership",
    "selfdestruct", "external_call", "is_proxy", "slippage_modifiable",
    "personal_slippage_modifiable", "anti_whale_modifiable",
    "honeypot_with_same_creator", "gas_abuse",
]
flags = {k: row[k] for k in risky if str(row.get(k, "0")) == "1"}

out = {
    "token_name": row.get("token_name"),
    "token_symbol": row.get("token_symbol"),
    "is_open_source": row.get("is_open_source"),
    "buy_tax": row.get("buy_tax"),
    "sell_tax": row.get("sell_tax"),
    "owner_address": row.get("owner_address") or None,
    "creator_address": row.get("creator_address") or None,
    "holder_count": row.get("holder_count"),
    "risk_flags": flags,
}
print(json.dumps(out, separators=(",", ":")))
' || exit 1
