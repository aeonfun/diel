# Protocol vulnerability index

One file per protocol type. Each lists the bug categories audits keep finding in that kind of protocol, with the detection heuristics and the false-positive cases for each. Step 3 picks the type (or two) the target is and loads only those files.

| Type | Pick it for | Categories |
|---|---|---|
| `algo-stables` | algorithmic or rebasing stablecoins, seigniorage | 12 |
| `bridge` | token bridges, lock-and-mint, message relayers | 18 |
| `cdp` | collateralized debt positions, vault-minted stablecoins | 21 |
| `cross-chain` | cross-chain messaging, omnichain tokens, LayerZero/CCIP apps | 20 |
| `decentralized-stablecoin` | fully onchain stablecoins not covered by `cdp` | 2 |
| `derivatives` | perps, futures, margin trading | 13 |
| `dexes` | AMMs, order books, swap routers, v4 hooks | 19 |
| `gaming` | onchain games, raffles, randomness | 12 |
| `indexes` | index tokens, basket rebalancing | 14 |
| `insurance` | cover pools, claims | 11 |
| `launchpad` | token launches, bonding curves, sales and vesting | 16 |
| `lending` | money markets, borrow and supply pools, liquidation | 17 |
| `leveraged-farming` | leveraged yield positions | 20 |
| `liquid-staking` | LSTs, restaking, validator deposits | 20 |
| `liquidity-manager` | concentrated-liquidity managers, LP vaults | 17 |
| `nft-lending` | NFT-collateral loans | 13 |
| `nft-marketplace` | NFT listings, auctions, royalties | 19 |
| `options-vault` | options protocols and vaults | 17 |
| `oracle` | price feeds and oracle adapters | 12 |
| `payments` | streams, subscriptions, escrow | 12 |
| `prediction-market` | prediction and betting markets | 8 |
| `privacy` | mixers, shielded pools, ZK verifiers | 12 |
| `reserve-currency` | treasury-backed reserve tokens | 4 |
| `rwa-lending` | real-world-asset credit pools | 13 |
| `rwa` | tokenized real-world assets | 16 |
| `services` | keepers, relayers, account abstraction, other infra | 20 |
| `staking-pool` | staking and reward distribution | 21 |
| `synthetics` | synthetic assets and debt pools | 22 |
| `uncollateralized-lending` | undercollateralized or credit-line lending | 4 |
| `yield-aggregator` | ERC4626 vaults, strategy routers | 16 |
| `yield` | yield sources, farms, reward emitters | 19 |

Source: [kadenzipfel/protocol-vulnerabilities-index](https://github.com/kadenzipfel/protocol-vulnerabilities-index) at `d1faa1a775c4fe46dc1c3324eb418bc095717f14`, generated from about 10,600 public audit findings. `generate.py` rebuilds these files from a clone of it. It keeps only the title, finding count, severity, detection heuristics and false positives: the code samples, remediation and reference tables that name audited protocols are left out.

Benchmark note: the source findings include public contest audits, some of which are also benchmark tasks (EVMbench has PoolTogether, Abracadabra, reNFT, Size, BendDAO, Canto, Init Capital and Taiko audits in it). Scores on those tasks with this index loaded are not clean.

MIT License, Copyright (c) 2026 kadenzipfel. Permission is hereby granted, free of charge, to any person obtaining a copy of this software and associated documentation files (the "Software"), to deal in the Software without restriction, including without limitation the rights to use, copy, modify, merge, publish, distribute, sublicense, and/or sell copies of the Software, and to permit persons to whom the Software is furnished to do so, subject to the following conditions: The above copyright notice and this permission notice shall be included in all copies or substantial portions of the Software. THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY, FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM, OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE SOFTWARE.
