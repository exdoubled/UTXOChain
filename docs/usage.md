# UTXOChain 使用指南

本指南在同一台电脑上运行三个节点。用 A 提交交易，让 B 出块，最后在 C 核对账本。首次运行建议使用三个空的数据目录，以便复现下文的高度和余额。

[项目首页](../README.md) · [三节点部署](#三节点部署) · [转账与区块确认](#转账与区块确认) · [打包策略对比](#打包策略对比) · [故障排查](#故障排查)

## 构建与部署

### 环境要求与编译

编译需要 Go 1.27 或更高版本。下文以 Windows PowerShell 为例，所有窗口都在包含 `go.mod` 的项目根目录中打开。三节点集成测试另需 Python 3。

```powershell
go build -o .\bin\utxochain.exe ./cmd/utxochain
```

### 三节点部署

节点之间通过本机回环地址上的 HTTP 接口同步区块和交易。示例采用线形拓扑，A 和 C 都只与 B 通信。如果已按首页的单节点示例启动了节点，请先在该窗口按 `Ctrl+C` 释放 8101 端口。

![三个本地节点的端口、邻居关系和数据库目录](architecture/三节点部署.svg)

在三个窗口中分别执行以下命令，并保持节点运行。`--listen` 指定本节点的监听地址，`--peer` 指定要连接的邻居。

**节点 A**

```powershell
.\bin\utxochain.exe node start --listen 127.0.0.1:8101 --data data/demo-a --peer 127.0.0.1:8102
```

**节点 B**

```powershell
.\bin\utxochain.exe node start --listen 127.0.0.1:8102 --data data/demo-b --peer 127.0.0.1:8101 --peer 127.0.0.1:8103
```

**节点 C**

```powershell
.\bin\utxochain.exe node start --listen 127.0.0.1:8103 --data data/demo-c --peer 127.0.0.1:8102
```

每个节点独占一个 `--data` 目录。重启时指定原目录即可恢复账本和交易池。要从空账本开始实验，给三个节点分别换用新的目录。

### 节点状态与同步

打开第四个 PowerShell 窗口，后续操作都在这个窗口执行。客户端默认连接 A，使用 `--node` 可指定其他节点。

```powershell
$exe = '.\bin\utxochain.exe'
$nodeB = '127.0.0.1:8102'
$nodeC = '127.0.0.1:8103'

& $exe chain status
& $exe --node $nodeB node peers
```

`chain status` 显示当前节点的链高度、最新区块哈希和待确认交易数。`node peers` 显示邻居的在线状态和同步记录。三个节点都启动后，B 的邻居列表中应当有 A 和 C。

## 转账与区块确认

### 钱包创建与初始资金

创建三个钱包，分别用于付款、收款和接收第二个区块的挖矿奖励。同一个地址的余额可以在任意节点查询。

```powershell
$payer = & $exe wallet new
$recipient = & $exe wallet new
$miner = & $exe wallet new
```

钱包默认保存在客户端的 `data/wallets/` 目录，可用 `--wallet-dir` 更改。目录中的 `*.key` 文件存放未加密的私钥，请只使用测试钱包。

新钱包的余额为 0。先让 A 挖一个区块，把 50 个单位的出块奖励发给付款人。

```powershell
& $exe mine $payer
```

`mine` 每次只启动一轮后台挖矿。看到 `mining started` 后，稍等片刻再查状态。

```powershell
& $exe chain status
& $exe wallet balance $payer
```

如果从空账本开始，出块后 `Height` 应为 `1`。等付款人的 `Confirmed` 变为 `50`，再提交转账。

### 交易提交与余额变化

在 A 提交一笔金额为 10、手续费为 1 的交易。钱包会在本地完成签名，节点接收成功后返回交易编号 `$txid`。

```powershell
$txid = & $exe tx send $payer $recipient 10 --fee 1
$txid
```

等 B 同步到这笔交易，查询它的状态和付款人的余额。

```powershell
& $exe --node $nodeB tx status $txid
& $exe --node $nodeB wallet balance $payer
```

当 `State` 为 `pending` 时，B 已经收到交易，但交易还没有写进区块。此时付款人的余额如下。

| 字段 | 数值 | 含义 |
| --- | ---: | --- |
| `Confirmed` | 50 | 主链上已确认的余额 |
| `Spendable` | 39 | 计入待确认交易后，当前还能花的金额 |
| `UTXOs` | 1 | 当前可以花费的交易输出数量 |

UTXO 指尚未花费的交易输出。付款人原来持有一笔面值为 50 的输出。转账时，钱包用掉这笔输出，生成两笔新输出，分别给收款人 10、给付款人找零 39。剩下的 1 是手续费。项目允许使用尚未确认的找零，所以出块前就能看到 `Spendable` 变为 39。

### 区块打包与跨节点验证

确认 B 上的交易状态为 `pending` 后，先预览候选区块，再比较两种打包策略。

```powershell
& $exe --node $nodeB block preview $miner
& $exe --node $nodeB block compare $miner --capacity 2048
```

预览中的 `Transactions` 应包含刚才的交易编号。此时只有一笔交易，两种策略的 `Fees` 都是 1。[共享父交易样例](#复现共享父交易的样例)给出了两种策略选出不同交易的例子。

让 B 挖矿，将奖励发给 `$miner`。

```powershell
& $exe --node $nodeB mine $miner
```

等待 C 同步新区块，再查询同一个交易编号。

```powershell
& $exe --node $nodeC tx status $txid
```

当状态变为 `confirmed` 时，在 C 核对三个钱包的余额。

```powershell
& $exe --node $nodeC wallet balance $payer
& $exe --node $nodeC wallet balance $recipient
& $exe --node $nodeC wallet balance $miner
```

| 钱包 | 已确认余额 | 计算方式 |
| --- | ---: | --- |
| 付款人 | 39 | 初始奖励 50 − 转账 10 − 手续费 1 |
| 收款人 | 10 | 收到转账 10 |
| 矿工 | 51 | 出块奖励 50 + 手续费 1 |

三者合计 100，正好等于两个区块发放的奖励总额。手续费从付款人转给了矿工。

`wallet balance` 默认只显示余额和输出数量。加上 `--utxos` 后，客户端会分页取回所有可用输出，方便核对找零来自哪笔交易。

```powershell
& $exe --node $nodeC wallet balance $payer --utxos
```

## 终端交互界面（TUI）

启动三个节点后，也可以在第四个窗口用键盘完成转账、预览和挖矿。`--address` 会预填付款地址，挖矿时也用这个地址接收奖励。

```powershell
& $exe tui --address $payer
```

| 按键 | 操作 |
| --- | --- |
| `1` / `2` / `3` | 切换到 A、B、C |
| `t` | 填写转账信息，核对后按 `Enter` 签名并提交 |
| `p` / `m` | 预览候选区块 / 启动一轮挖矿 |
| `Esc` / `q` | `Esc` 返回上一页，`q` 在预览页返回、在主界面退出 |

退出 TUI 后，节点会继续运行。要停止节点，在各自的窗口按 `Ctrl+C`。

## 打包策略对比

`block preview` 生成一个候选区块，`block compare` 在同一链头、同一批待确认交易和相同容量下分别运行两种算法。这两个命令都不会启动挖矿。建议在交易仍为 `pending` 时运行。

```powershell
& $exe --node $nodeB block compare $miner --capacity 2048 --json
```

| 字段 | 含义 |
| --- | --- |
| `Capacity` | 整个区块的字节上限，默认 65,536 字节，包括区块头、交易计数、奖励交易和每笔交易的长度字段 |
| `Clusters` | 按依赖关系划分的交易簇及其候选生成方式 |
| `Ancestor`、`Cluster` | 两种算法各自选中的交易、手续费和区块字节数 |
| `Selected` | 默认挖矿采用的方案。手续费相同时优先保留分簇方案 |

不加 `--json` 时，比较表按簇列出交易池中的每笔交易。`Ancestor rank` 和 `Cluster rank` 分别表示这笔交易在祖先费率法和分簇法生成的候选区块中的位置。短横线 `-` 表示对应策略未选中这笔交易。

两种策略都将选中的普通交易按入池顺序排列，从 `1` 开始编号，Coinbase 不参与编号。即使算法先选中一笔高费率交易，它也可能排在更早入池的交易之后。

### 复现共享父交易的样例

手动转账示例中只有一笔交易，两种算法会得到相同结果。下面的用例构造了六笔交易，其中两笔子交易共享同一笔父交易。在包含 `tests/` 的项目根目录运行以下命令即可比较两种算法，无需启动节点。

```powershell
go test -v -count=1 -run '^TestPolicyComparison$/^shared$' ./tests
```

预期输出中的 `capacity=1093` 对应手续费 18 和 21，`capacity=65536` 时两边都是 39。依赖图、候选生成与大簇回退见[架构设计第 9 章](design.md#9-交易依赖与区块打包策略)。

### 交易池容量与驱逐规则

每个节点最多保留 256 笔待确认交易。移除父交易时，依赖它的后续交易也得一起移除。因此，交易池满后，节点会把每笔交易和它的全部后代作为一组计算费率，同时保留新交易依赖的所有祖先。只有新交易的费率高于可移除交易组中的最低费率，节点才会腾出空间。具体算例见[交易池满时的驱逐规则](design.md#97-交易池满时的驱逐规则)。

## 故障排查

| 现象 | 原因与处理 |
| --- | --- |
| 另一个节点显示 `unknown` | 该节点暂时查不到交易。先在提交交易的节点核对编号，再用 `node peers` 检查邻居状态和 `LastError`。 |
| 发送后断线，提交结果待确认 | 在 TUI 按 `Enter` 查询原交易。命令行使用原钱包目录和相同的付款地址、收款地址、金额及手续费重试。客户端会先查原交易，必要时重发同一笔签名交易。 |
| 已确认的交易重新变成 `pending` | 节点切换到了更长的有效分支。旧分支中的交易如果仍然有效，就可能重新进入交易池。`side-branch` 表示目前只能在侧链上查到这笔交易。 |
| 节点启动时提示目录已被占用 | 检查其他节点的 `--data` 参数。同一目录不能同时供两个运行中的节点使用。 |

**收到成功回执后，再次执行相同的 `tx send` 会发起一笔新付款。**

## 自动化测试

以下命令需要项目根目录下的 `tests/`。集成脚本会自行创建临时目录并分配端口，验证跨节点转账、离线同步、分叉切换、重启恢复和打包收益。无需预先启动节点。

手动示例为矿工单独创建了地址。集成脚本将第二个区块的奖励也发给收款人，因此它核对的余额是付款人 39、收款人 61。

```powershell
go test -count=1 ./...
python .\tests\integration\three_nodes.py .\bin\utxochain.exe
go test -run '^$' -bench 'BenchmarkPolicySelection|BenchmarkFullLine' -benchmem ./tests
```

要检查并发读写，可再运行 `go test -race -count=1 ./...`。Windows 上的竞态检测需要 Go 能调用的 C 编译器。
