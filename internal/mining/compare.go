package mining

import (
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
	t, err := prepare(parent, entries, address, "cluster", capacity)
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
			cluster.Transactions = append(cluster.Transactions, entries[i].Tx.ID())
		}
		result.Clusters = append(result.Clusters, cluster)
	}
	_, result.Ancestor = t.assemble("ancestor")
	_, result.Cluster = t.assemble("cluster")
	result.Selected = preferred(result.Ancestor, result.Cluster)
	return result, nil
}
