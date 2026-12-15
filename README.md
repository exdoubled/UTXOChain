# UTXOChain

UTXOChain 是用 Go 实现的区块链系统，也是《区块链技术》课程的个人项目。系统采用未花费交易输出（UTXO）模型记账，通过工作量证明（PoW）出块。

在一台电脑上就能运行三个独立节点，观察一笔交易从钱包签名、节点间传播到写入区块的全过程。也可以让节点离线出块，重连后观察主链切换，以及旧分支上的交易如何重新进入交易池。

节点可以按祖先费率或交易簇打包交易。用 `block compare` 可以对比两种策略各自选中了哪些交易、能收取多少手续费。

[系统架构](#系统架构) · [核心设计](#核心设计) · [快速开始](#快速开始) · [使用指南](docs/usage.md) · [设计文档](docs/design.md)

## 系统架构

![节点内部架构。签名交易通过校验后进入交易池，本地和邻居的区块采用相同的校验流程。](docs/architecture/节点内部架构.svg)

节点引擎 [`Engine`](internal/node/engine.go) 协调交易池、主链和数据库。无论交易来自本地钱包还是邻居，节点都要独立验签并检查输入。矿工用交易池快照构造候选区块，挖矿期间节点仍能响应查询和同步请求。

| 模块 | 主要实现 |
| --- | --- |
| 账本与钱包 | UTXO 输入与找零、secp256k1 签名验证、Coinbase 奖励、Merkle 根 |
| 共识与分叉 | 固定难度 PoW、后台挖矿、等高分支保留、主链切换与交易重新入池 |
| 交易池与挖矿 | 未确认交易依赖、满池驱逐、候选区块预览及打包策略对比 |
| 存储与恢复 | 每个节点使用独立的 SQLite 数据库，重启时重放区块并核对账本状态 |
| 节点通信 | HTTP / JSON 清单同步、按需下载、离线追赶和邻居状态查询 |

**技术栈**　节点基于 Go 1.27、`net/http` 和 `modernc.org/sqlite`，签名使用 `btcec/v2`。命令行和终端界面分别使用 Cobra 和 Bubble Tea。依赖版本见 [go.mod](go.mod)。

## 核心设计

### 主链切换与交易恢复

节点记录每个区块消耗和创建的输出。验证侧链区块时，节点先把 UTXO 集合的副本回退到共同祖先，再沿目标分支重放到待验证区块的父块。固定难度下，每个块代表相同的工作量，节点只在新分支严格更高时切换主链。

切换时，旧分支中的普通交易会再次接受校验。输入仍然可用的交易可以重新入池，已在新链确认或与新链冲突的交易会被排除。节点在同一个 SQLite 事务里保存主链路径、UTXO 变更和重建后的交易池，提交成功后再更新内存状态。

### 基于交易依赖的区块打包

如果子交易花费了尚未确认的父交易输出，矿工就必须先打包父交易。两笔子交易分别花费同一父交易的不同输出时，父交易只占一次区块空间。

| 策略 | 选择方法 |
| --- | --- |
| `ancestor` | 把每笔交易与尚未入选的祖先作为一组。每轮从剩余空间能容纳的组中，选择每字节手续费最高的一组。 |
| `cluster` | 按依赖关系划分交易簇。簇内至多 8 笔时枚举合法组合，更大的簇使用贪心算法生成候选，再用动态规划分配各簇的区块空间。 |

`block compare` 固定链头、交易池快照和容量上限，列出每笔普通交易在两个候选区块中的位置，并分别汇总区块字节数和手续费。存在大簇且多个簇竞争空间时，默认策略会比较两种结果，选择手续费更高的方案。

## 快速开始

需要 Go 1.27 或更高版本。以下命令在项目根目录的 PowerShell 中执行。节点仅支持本机回环地址，私钥以明文保存在本地，请只使用测试钱包。

### 单节点运行

在第一个窗口编译并启动节点，默认监听 `127.0.0.1:8101`。示例从空账本开始，若 `data/solo` 已有数据，请换用新的目录。

```powershell
go build -o .\bin\utxochain.exe ./cmd/utxochain
.\bin\utxochain.exe node start --data data/solo
```

在第二个窗口创建钱包并挖出第一个区块。

```powershell
$exe = '.\bin\utxochain.exe'
$payer = & $exe wallet new
$recipient = & $exe wallet new
& $exe mine $payer
& $exe wallet balance $payer
```

`mine` 在后台执行。等上面的余额查询显示 `Confirmed` 为 50，再转账并预览下一块。如果余额仍为 0，只需再次查询。

```powershell
$txid = & $exe tx send $payer $recipient 10 --fee 1
& $exe tx status $txid
& $exe block compare $payer --capacity 2048
& $exe tui --address $payer
```

![UTXOChain 终端界面，节点 A 的链高度为 1，交易池中有一笔待确认交易](docs/tui.png)

在终端界面（TUI）按 `p` 预览候选区块，按 `q` 返回主界面，再按 `m` 挖矿。高度升到 2 后按 `q` 退出，核对交易状态和收款人余额。

```powershell
& $exe tx status $txid
& $exe wallet balance $recipient
```

交易状态应为 `confirmed`，收款人的已确认余额应为 10。这个例子中付款人同时也是矿工，因此余额为 90，其中 39 来自找零，51 来自第二个区块的奖励和手续费。

### 三节点部署

```text
A (8101)  ←→  B (8102)  ←→  C (8103)
```

先停止占用 8101 端口的单节点，再按[三节点部署指南](docs/usage.md#三节点部署)启动三个进程。A 和 C 仅通过 B 同步。示例在 A 付款、B 出块、C 查询，最终付款人、收款人和独立矿工的余额分别为 **39、10、51**。

## 项目结构

| 源码入口 | 职责 |
| --- | --- |
| [cmd/utxochain](cmd/utxochain) · [internal/tui](internal/tui) | 命令解析、交互界面 |
| [internal/wallet](internal/wallet) · [internal/ledger](internal/ledger) | 钱包、交易与区块验证 |
| [internal/chain](internal/chain) · [internal/storage](internal/storage) | 分支管理、交易索引、持久化 |
| [internal/mempool](internal/mempool) · [internal/mining](internal/mining) | 交易池、驱逐策略与候选区块构造 |
| [internal/node](internal/node) · [internal/p2p](internal/p2p) | 节点引擎、HTTP 接口与邻居同步 |

## 测试

以下命令需要本地 `tests/` 目录。三节点集成测试还需要 Python 3 和上面编译的可执行文件。脚本会自行分配端口并创建临时数据目录。

```powershell
go test -count=1 ./...
go test -v -count=1 -run 'TestPolicyComparison|TestClusterFeeFloor' ./tests
python .\tests\integration\three_nodes.py .\bin\utxochain.exe
```

[完整使用指南](docs/usage.md) · [架构设计（Markdown）](docs/design.md) · [架构设计（PDF）](docs/design.pdf)

## 参考资料

- [Bitcoin 白皮书](https://bitcoin.org/bitcoin.pdf)，交易、工作量证明与节点间的区块传播。
- [btcsuite/btcd](https://github.com/btcsuite/btcd)，Go 全节点实现及本项目使用的密码学组件。
- [Bitcoin Optech · Cluster Mempool](https://bitcoinops.org/en/topics/cluster-mempool/)，交易依赖、费率与共享父交易问题。
- [Introduction to cluster linearization](https://delvingbitcoin.org/t/introduction-to-cluster-linearization/1032)，交易簇的划分和排序思路。
