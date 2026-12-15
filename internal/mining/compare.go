package mining

import (
	"context"
	"utxochain/internal/ledger"
	"utxochain/internal/mempool"
)

// Cluster groups transactions connected by unconfirmed spends. Method records how
// candidates were generated for this group.
//
// Cluster 将由未确认花费相连的交易归为一簇。Method 标明该簇如何生成候选组合。
type Cluster struct {
	Method       string
	Transactions []ledger.Hash
}

// Comparison keeps both raw policy results. Selected is what the default miner would
// use, including any fallback to the ancestor policy.
//
// Comparison 保留两种策略的原始结果。Selected 表示默认矿工最终采用的方案，
// 包括回退到祖先策略的情况。
type Comparison struct {
	Tip               ledger.Hash
	TipHeight         uint64
	Capacity          int
	Clusters          []Cluster
	Ancestor, Cluster Preview
	Selected          Preview
}

// Compare runs both policies on one dependency graph with the same byte budget. A
// change in fees then reflects the selection policy alone.
//
// Compare 在同一依赖图和字节预算下运行两种策略，手续费差异只来自交易选择方式。
func Compare(parent ledger.Header, entries []mempool.Entry, address string, capacity int) (Comparison, error) {
	return CompareContext(context.Background(), parent, entries, address, capacity)
}

// CompareContext allows cancellation during graph construction and selection.
// Entries must be in pool admission order.
//
// CompareContext 允许在构图和选择交易期间取消计算。输入条目必须按入池顺序排列。
func CompareContext(ctx context.Context, parent ledger.Header, entries []mempool.Entry, address string, capacity int) (Comparison, error) {
	t, err := prepare(ctx, parent, entries, address, "cluster", capacity)
	if err != nil {
		return Comparison{}, err
	}
	result := Comparison{Tip: parent.Hash(), TipHeight: parent.Height, Capacity: capacity, Clusters: make([]Cluster, 0, len(t.groups))}
	for _, group := range t.groups {
		cluster := Cluster{Method: "exact", Transactions: make([]ledger.Hash, 0, len(group))}
		if len(group) > exactClusterLimit {
			cluster.Method = "ancestor-fallback"
		}
		for _, i := range group {
			cluster.Transactions = append(cluster.Transactions, t.all[i].id)
		}
		result.Clusters = append(result.Clusters, cluster)
	}
	_, result.Ancestor, err = t.selectTransactions(ctx, "ancestor")
	if err != nil {
		return Comparison{}, err
	}
	_, result.Cluster, err = t.selectTransactions(ctx, "cluster")
	if err != nil {
		return Comparison{}, err
	}
	result.Selected = preferred(result.Ancestor, result.Cluster)
	return result, nil
}
