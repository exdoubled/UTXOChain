package mining

import (
	"context"
	"utxochain/internal/ledger"
	"utxochain/internal/mempool"
)

type Cluster struct {
	Method       string
	Transactions []ledger.Hash
}

type Comparison struct {
	Tip               ledger.Hash
	TipHeight         uint64
	Capacity          int
	Clusters          []Cluster
	Ancestor, Cluster Preview
	Selected          Preview
}

// Compare uses a single dependency graph and byte budget for both policies.
func Compare(parent ledger.Header, entries []mempool.Entry, address string, capacity int) (Comparison, error) {
	return CompareContext(context.Background(), parent, entries, address, capacity)
}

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
