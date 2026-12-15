"""Exercise the built CLI on three loopback processes in a fresh temporary directory."""
# 在全新的临时目录中启动三个回环节点进程，通过编译好的命令行程序执行集成测试。
import json
import os
import socket
import subprocess
import sys
import tempfile
import time
from pathlib import Path

exe = str(Path(sys.argv[1]).resolve())
# Reserve all three sockets together so the OS cannot assign the same port twice
# during selection.
# 同时保留三个套接字，避免操作系统在选取端口时重复分配同一端口。
sockets = [socket.socket() for _ in range(3)]
for s in sockets:
    s.bind(("127.0.0.1", 0))
ports = [f"127.0.0.1:{s.getsockname()[1]}" for s in sockets]
for s in sockets:
    s.close()
processes = {}
flags = getattr(subprocess, "CREATE_NO_WINDOW", 0)

def cli(i, *args):
    return subprocess.check_output(
        [exe, "--node", ports[i], "--wallet-dir", str(Path(base) / "wallets"), *args],
        text=True, encoding="utf-8", stderr=subprocess.PIPE, timeout=15, creationflags=flags,
    ).strip()

def query(i, *args):
    return json.loads(cli(i, *args))

def wait(check, label):
    until = time.monotonic() + 40
    while time.monotonic() < until:
        try:
            if check():
                return
        except (subprocess.CalledProcessError, OSError):
            pass
        time.sleep(.2)
    raise AssertionError(label)

def start(i, peers):
    args = [exe, "node", "start", "--data", str(Path(base) / str(i)), "--listen", ports[i]]
    for peer in peers:
        args += ["--peer", ports[peer]]
    processes[i] = subprocess.Popen(args, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, creationflags=flags)
    wait(lambda: query(i, "chain", "status")["Height"] >= 0, f"node {i} unavailable")

def stop(i):
    proc = processes.pop(i)
    proc.terminate()
    proc.wait(timeout=10)

# The command only starts the miner. Wait for the height change before using the new
# reward.
# 命令只负责启动挖矿。要等链高度增加后，才能使用新奖励。
def mine(i, address):
    height = query(i, "chain", "status")["Height"]
    cli(i, "mine", address)
    wait(lambda: query(i, "chain", "status")["Height"] == height + 1, "miner did not advance")

# Equal heights can hide a fork. Require all three nodes to report the same tip
# hash.
# 相同高度可能对应不同分支。必须核对三个节点的链头哈希是否一致。
def converge(height):
    def ready():
        states = [query(i, "chain", "status") for i in range(3)]
        return all(s["Height"] == height for s in states) and len({s["Tip"] for s in states}) == 1
    wait(ready, f"height {height} not synchronized")

with tempfile.TemporaryDirectory() as base:
    try:
        a, b, c = [cli(0, "wallet", "new") for _ in range(3)]
        # Include both a duplicate and the node itself. Only
        # one remote peer should remain after normalization.
        # 同时配置重复地址和节点自身的地址。
        # 规范化并去重后应当只剩一个邻居。
        start(0, [1, 1, 0])
        wait(lambda: query(0, "node", "peers")[0]["FailedSyncs"] > 0, "offline peer observation")
        offline = query(0, "node", "peers")
        assert len(offline) == 1 and offline[0]["State"] == "offline" and offline[0]["LastError"]
        start(1, [0, 2]); start(2, [1])
        wait(lambda: query(0, "node", "peers")[0]["SuccessfulSyncs"] > 0, "peer recovery")
        online = query(0, "node", "peers")[0]
        assert online["State"] == "online" and online["Address"] == "http://" + ports[1]
        assert online["LastSync"] and online["LastSuccess"] and online["LastContact"] and not online.get("LastError")
        mine(0, a); converge(1)
        tx = cli(0, "tx", "send", a, b, "10", "--fee", "1")
        wait(lambda: query(2, "tx", "status", tx)["State"] == "pending", "two-hop transaction")
        p = query(1, "block", "preview", b)
        assert p["Transactions"] == [tx] and p["Fees"] == 1 and p["Bytes"] > 0
        table = cli(1, "block", "compare", b, "--capacity", "2048")
        assert "Ancestor rank" in table and "Cluster rank" in table
        assert ["1", "exact", "1", "1", tx] in [row.split() for row in table.splitlines()]
        compare = query(1, "block", "compare", b, "--capacity", "2048", "--json")
        assert compare["Tip"] == query(1, "chain", "status")["Tip"] and compare["Capacity"] == 2048
        assert compare["Ancestor"]["Transactions"] == compare["Cluster"]["Transactions"] == [tx]
        assert compare["Ancestor"]["Fees"] == compare["Cluster"]["Fees"] == 1
        assert compare["Clusters"] == [{"Method": "exact", "Transactions": [tx]}]
        counts = query(2, "node", "peers")[0]
        assert counts["BlocksDownloaded"] >= 1 and counts["TransactionsDownloaded"] >= 1
        print("PASS peer offline/recovery, download counters and same-snapshot comparison")
        # Restart C without peers so the pending payment can
        # only come from its own database.
        # 让 C 在没有邻居的情况下重启，
        # 确保待确认付款只能来自本地数据库。
        stop(2); start(2, [])
        assert query(2, "tx", "status", tx)["State"] == "pending"
        stop(2); mine(1, b); start(2, [1]); converge(2)
        assert query(2, "wallet", "balance", a)["Confirmed"] == 39
        assert query(2, "wallet", "balance", b)["Confirmed"] == 61
        print("PASS signed payment, two hops, persisted pool, offline catch-up and balances")
        # Isolate A before payment so the branch built by B
        # and C cannot confirm the same transaction.
        # 付款前先隔离 A，避免 B 和 C 构建的分支也确认同一笔交
        # 易。
        stop(0); stop(1); start(0, []); start(1, [2])
        orphan = cli(0, "tx", "send", a, c, "5")
        mine(0, a)
        assert query(0, "tx", "status", orphan)["State"] == "confirmed"
        mine(1, b); mine(1, b)
        wait(lambda: query(2,"chain","status")["Height"] == 4, "remote longer branch")
        stop(0); start(0, [1]); converge(4)
        assert query(0, "tx", "status", orphan)["State"] == "pending"
        assert query(0, "wallet", "balance", c)["Confirmed"] == 0
        stop(1); start(1, [0,2]); mine(0,a); converge(5)
        assert query(2, "wallet", "balance", c)["Confirmed"] == 5
        stop(0); start(0, []); converge(5)
        print("PASS independent forks, rollback, return to pool, reconfirmation and restart")
        payer, child_wallet, one, two, three, sink = [cli(0, "wallet", "new") for _ in range(6)]
        for address in (payer, one, two, three):
            mine(0, address)
        def send(source, target, amount, fee):
            return cli(0, "tx", "send", source, target, str(amount), "--fee", str(fee))
        family = [send(payer, child_wallet, 20, 1), send(child_wallet, sink, 10, 10), send(payer, sink, 19, 10)]
        # Measure the signed family before adding its
        # competitors. Signature lengths can change the
        # exact byte budget.
        # 先按已签名的父子交易测量区块大小，再加入竞争交易。
        # 签名长度会影响精确的字节预算。
        cap = str(query(0, "block", "preview", sink)["Bytes"])
        singles = [send(source, sink, 44, 6) for source in (one, two, three)]
        args = ("block", "compare", sink, "--capacity", cap)
        comparison = query(0, *args, "--json")
        assert comparison["Ancestor"]["Fees"] == 18 and comparison["Cluster"]["Fees"] == 21
        assert comparison["Ancestor"]["Transactions"] == singles and comparison["Cluster"]["Transactions"] == family
        table = cli(0, *args)
        rows = [row.split() for row in table.splitlines() if row.split() and row.split()[0].isdigit()]
        expected = []
        for i, group in enumerate(comparison["Clusters"], 1):
            for txid in group["Transactions"]:
                ranks = [str(ids.index(txid) + 1) if txid in ids else "-" for ids in (singles, family)]
                expected.append([str(i), group["Method"], *ranks, txid])
        assert rows == expected
        print("PASS CLI comparison: 18 vs 21, both rank columns and excluded transactions")
    finally:
        for i in list(processes):
            stop(i)
