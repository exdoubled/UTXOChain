// Package mining selects transactions and assembles candidate blocks for proof of
// work.
//
// mining 包选择交易并组装候选块，供矿工搜索工作量证明。
package mining

import (
	"context"
	"errors"
	"math"
	"math/bits"
	"sort"
	"time"
	"utxochain/internal/ledger"
	"utxochain/internal/mempool"
)

// Eight entries cap exhaustive search at 256 subsets per cluster. Larger clusters
// contribute greedy prefixes, which can miss a useful combination.
//
// 每簇最多对八笔交易做精确枚举，对应至多 256 个子集。更大的簇只保留贪心选择的前缀，
// 可能遗漏有价值的组合。
const exactClusterLimit = 8

type item struct {
	entry   mempool.Entry
	id      ledger.Hash
	cost    int
	parents []int
	// Each bit names one pool position. The set includes the transaction itself.
	// 每一位对应一个入池序号，集合中也包含交易自身。
	ancestors []uint64
}

func (it *item) includes(j int) bool {
	return it.ancestors[j/64]&(uint64(1)<<uint(j%64)) != 0
}

type choice struct {
	indices []int
	size    int
	fee     int64
}

func items(ctx context.Context, entries []mempool.Entry) ([]item, [][]int, error) {
	all := make([]item, len(entries))
	index := map[ledger.Hash]int{}
	neighbors := make([][]int, len(entries))
	for i, e := range entries {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		all[i].id = e.Tx.ID()
		index[all[i].id] = i
	}
	for i, e := range entries {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		// Parents precede their children. Unioning their bitsets counts a shared
		// ancestor only once, even across multiple paths.
		// 父交易先于子交易入池。合并父交易的位集后，多条路径指向的同一祖先只会计入一次。
		members := make([]uint64, (len(entries)+63)/64)
		members[i/64] = uint64(1) << uint(i%64)
		all[i].entry = e
		all[i].cost = 8 + e.Tx.Size()
		all[i].ancestors = members
		seen := map[int]bool{}
		for _, in := range e.Tx.Inputs {
			if j, ok := index[in.Previous.TxID]; ok && !seen[j] {
				seen[j] = true
				all[i].parents = append(all[i].parents, j)
				for k, word := range all[j].ancestors {
					members[k] |= word
				}
				neighbors[i] = append(neighbors[i], j)
				neighbors[j] = append(neighbors[j], i)
			}
		}
	}
	seen := make([]bool, len(all))
	var groups [][]int
	for i := range all {
		if seen[i] {
			continue
		}
		group := []int{i}
		seen[i] = true
		for j := 0; j < len(group); j++ {
			for _, k := range neighbors[group[j]] {
				if !seen[k] {
					seen[k] = true
					group = append(group, k)
				}
			}
		}
		sort.Ints(group)
		groups = append(groups, group)
	}
	return all, groups, nil
}

// Compare fee rates by cross multiplication. Both halves of each product matter
// because a fee times a byte count can overflow 64 bits.
//
// 交叉相乘比较费率。手续费与字节数的乘积可能超过 64 位，
// 因此必须同时比较乘积的高位和低位。
func denser(a, b choice) bool {
	ah, al := bits.Mul64(uint64(a.fee), uint64(b.size))
	bh, bl := bits.Mul64(uint64(b.fee), uint64(a.size))
	if ah != bh {
		return ah > bh
	}
	if al != bl {
		return al > bl
	}
	return a.size < b.size
}

// Each package starts with all distinct ancestors. Once selected, a member must be
// subtracted from every package that still counts it.
//
// 每个候选包初始包含所有去重后的祖先。一笔交易入选后，
// 每个仍包含它的候选包都要扣除它的费用和大小。
func greedy(ctx context.Context, all []item, group []int, budget int) ([]choice, error) {
	remaining := make([]choice, len(all))
	for _, i := range group {
		for _, j := range group {
			if all[i].includes(j) {
				remaining[i].size += all[j].cost
				remaining[i].fee += all[j].entry.Fee
			}
		}
	}
	out := []choice{{}}
	current := choice{indices: make([]int, 0, len(group))}
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		best := -1
		for _, i := range group {
			pkg := remaining[i]
			if pkg.size > 0 && current.size+pkg.size <= budget && (best < 0 || denser(pkg, remaining[best])) {
				best = i
			}
		}
		if best < 0 {
			break
		}
		current.size += remaining[best].size
		current.fee += remaining[best].fee
		for _, j := range group {
			if remaining[j].size == 0 || !all[best].includes(j) {
				continue
			}
			current.indices = append(current.indices, j)
			for _, i := range group {
				if all[i].includes(j) {
					remaining[i].size -= all[j].cost
					remaining[i].fee -= all[j].entry.Fee
				}
			}
		}
		// Every prefix shares the same backing array. Sorting one in place would
		// also reorder previously saved choices.
		// 所有前缀共用底层数组。原地排序其中一个前缀，也会改变先前保存的候选顺序。
		out = append(out, current)
	}
	return out, nil
}
func options(ctx context.Context, all []item, group []int, budget int) ([]choice, error) {
	if len(group) > exactClusterLimit {
		return greedy(ctx, all, group, budget)
	}
	local := map[int]int{}
	for i, j := range group {
		local[j] = i
	}
	var out []choice
	for mask := 0; mask < 1<<len(group); mask++ {
		c := choice{}
		valid := true
		for i, j := range group {
			if mask&(1<<i) == 0 {
				continue
			}
			for _, p := range all[j].parents {
				if mask&(1<<local[p]) == 0 {
					valid = false
					break
				}
			}
			c.indices = append(c.indices, j)
			c.fee += all[j].entry.Fee
			c.size += all[j].cost
		}
		if valid && c.size <= budget {
			out = append(out, c)
		}
	}
	return out, nil
}
func better(fee int64, count int, prevFee int64, prevCount int) bool {
	return fee > prevFee || (fee == prevFee && count > prevCount)
}

type state struct {
	fee         int64
	count, size int
	prev        *state
	picked      []int
}

// combine can discard a state if another uses fewer bytes and scores at least
// as well. Independent clusters allow the same later choices in the space left over.
//
// combine 剪枝时，若另一方案占用字节更少且得分不低，就可以丢弃当前方案。
// 各簇相互独立，换用更省空间的方案后，原本能选的后续组合仍然放得下。
func combine(ctx context.Context, states []*state, opts []choice, budget int, bySize map[int]state) ([]*state, error) {
	clear(bySize)
	for _, prev := range states {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		for _, o := range opts {
			size := prev.size + o.size
			if size > budget {
				continue
			}
			fee := prev.fee + o.fee
			n := prev.count + len(o.indices)
			old, found := bySize[size]
			if !found || better(fee, n, old.fee, old.count) {
				bySize[size] = state{fee, n, size, prev, o.indices}
			}
		}
	}
	sizes := make([]int, 0, len(bySize))
	for s := range bySize {
		sizes = append(sizes, s)
	}
	sort.Ints(sizes)
	// All reads from states are complete. Reuse its slice and bypass empty choices
	// so reconstruction follows only groups that contributed transactions.
	// 旧状态已经读完，可以复用切片。跳过空选项后，回溯时只需访问实际选入交易的簇。
	out := states[:0]
	for _, s := range sizes {
		v := bySize[s]
		if len(out) == 0 || better(v.fee, v.count, out[len(out)-1].fee, out[len(out)-1].count) {
			if len(v.picked) == 0 {
				out = append(out, v.prev)
			} else {
				winner := v
				out = append(out, &winner)
			}
		}
	}
	return out, nil
}

// Preview lists ordinary transaction IDs in block order. Bytes includes the header
// and reward as well.
//
// Preview 按区块顺序列出普通交易编号。Bytes 还包含区块头和奖励交易占用的空间。
type Preview struct {
	Policy       string
	Transactions []ledger.Hash
	Fees         int64
	Bytes        int
}

// Equal fees preserve the cluster policy's own tie-breaking rules.
//
// 手续费相同时保留分簇策略的结果，沿用它对同额方案的取舍。
func preferred(ancestor, cluster Preview) Preview {
	if ancestor.Fees > cluster.Fees {
		return ancestor
	}
	return cluster
}

// Build assembles a candidate from entries in admission order. Capacity covers the
// whole encoded block, including its reward.
//
// Build 根据按入池顺序排列的交易组装候选块。容量限制适用于包含奖励交易在内的整个编码区
// 块。
func Build(parent ledger.Header, entries []mempool.Entry, address, policy string, capacity int) (ledger.Block, Preview, error) {
	return BuildContext(context.Background(), parent, entries, address, policy, capacity)
}

// PreviewContext applies the same fallback as Build without constructing a Merkle
// tree.
//
// PreviewContext 使用与 Build 相同的回退规则，预览时省去构造 Merkle 树的开销。
func PreviewContext(ctx context.Context, parent ledger.Header, entries []mempool.Entry, address, policy string, capacity int) (Preview, error) {
	t, err := prepare(ctx, parent, entries, address, policy, capacity)
	if err != nil {
		return Preview{}, err
	}
	_, info, err := t.pick(ctx, policy)
	return info, err
}

func (t template) pick(ctx context.Context, policy string) ([]int, Preview, error) {
	indices, info, err := t.selectTransactions(ctx, policy)
	if err != nil {
		return nil, Preview{}, err
	}
	if policy == "cluster" && t.needsBaseline() {
		alt, ancestor, err := t.selectTransactions(ctx, "ancestor")
		if err != nil {
			return nil, Preview{}, err
		}
		if preferred(ancestor, info).Policy == "ancestor" {
			indices, info = alt, ancestor
		}
	}
	return indices, info, nil
}

// BuildContext assembles an unmined block. The caller must keep entries immutable
// while the block references their transaction data.
//
// BuildContext 组装尚未挖矿的区块。只要区块仍引用输入条目中的交易数据，
// 调用方就必须保持这些条目只读。
func BuildContext(ctx context.Context, parent ledger.Header, entries []mempool.Entry, address, policy string, capacity int) (ledger.Block, Preview, error) {
	t, err := prepare(ctx, parent, entries, address, policy, capacity)
	if err != nil {
		return t.base, Preview{}, err
	}
	indices, info, err := t.pick(ctx, policy)
	if err != nil {
		return ledger.Block{}, Preview{}, err
	}
	// Only the winning selection needs a Merkle root. Its fees also change the
	// reward transaction ID.
	// 只为最终选中的方案计算 Merkle 根。该方案的手续费也会改变奖励交易的编号。
	b := t.base
	b.Transactions = make([]ledger.Transaction, 1, len(indices)+1)
	b.Transactions[0] = t.base.Transactions[0].Clone()
	b.Transactions[0].Outputs[0].Amount += info.Fees
	for _, i := range indices {
		b.Transactions = append(b.Transactions, t.all[i].entry.Tx)
	}
	b.Header.MerkleRoot = ledger.MerkleRoot(b.Transactions)
	if err := ctx.Err(); err != nil {
		return ledger.Block{}, Preview{}, err
	}
	return b, info, nil
}

type template struct {
	base   ledger.Block
	all    []item
	groups [][]int
	budget int
}

// Exact enumeration covers every feasible subset. With one large cluster, greedy
// already uses the full budget. Only competing clusters can make a skipped subset
// preferable to a saved prefix.
//
// 精确枚举覆盖全部可行子集。只有一个大簇时，贪心算法已按全部预算选取交易。
// 多个簇竞争空间时，被跳过的子集才可能优于已保存的前缀。
func (t template) needsBaseline() bool {
	if len(t.groups) < 2 {
		return false
	}
	for _, group := range t.groups {
		if len(group) > exactClusterLimit {
			return true
		}
	}
	return false
}

func prepare(ctx context.Context, parent ledger.Header, entries []mempool.Entry, address, policy string, capacity int) (template, error) {
	var t template
	if err := ctx.Err(); err != nil {
		return t, err
	}
	if parent.Height == math.MaxUint64 {
		return t, errors.New("block height exhausted")
	}
	remaining := int64(math.MaxInt64 - ledger.Subsidy)
	for _, entry := range entries {
		if entry.Fee < 0 || entry.Fee > remaining {
			return t, errors.New("pool fee total out of range")
		}
		remaining -= entry.Fee
	}
	if !ledger.ValidAddress(address) {
		return t, errors.New("invalid mining address")
	}
	if policy != "cluster" && policy != "ancestor" {
		return t, errors.New("unknown mining policy")
	}
	reward := ledger.Reward(parent.Height+1, address, ledger.Subsidy)
	now := time.Now()
	if err := parent.CheckFutureTime(now); err != nil {
		return t, err
	}
	t.base = ledger.Block{Header: ledger.Header{Parent: parent.Hash(), Height: parent.Height + 1, Timestamp: max(now.Unix(), parent.Timestamp)}, Transactions: []ledger.Transaction{reward}}
	if capacity < t.base.Size() || capacity > ledger.MaxBlockBytes {
		return t, errors.New("invalid block capacity")
	}
	t.budget = capacity - t.base.Size()
	var err error
	t.all, t.groups, err = items(ctx, entries)
	return t, err
}

func (t template) selectTransactions(ctx context.Context, policy string) ([]int, Preview, error) {
	var info Preview
	if err := ctx.Err(); err != nil {
		return nil, info, err
	}
	all, groups, budget := t.all, t.groups, t.budget
	var indices []int
	if policy == "ancestor" {
		order := make([]int, len(all))
		for i := range order {
			order[i] = i
		}
		opts, err := greedy(ctx, all, order, budget)
		if err != nil {
			return nil, info, err
		}
		indices = opts[len(opts)-1].indices
	} else {
		states := []*state{{}}
		bySize := make(map[int]state)
		for _, group := range groups {
			opts, err := options(ctx, all, group, budget)
			if err != nil {
				return nil, info, err
			}
			states, err = combine(ctx, states, opts, budget, bySize)
			if err != nil {
				return nil, info, err
			}
		}
		for s := states[len(states)-1]; s != nil; s = s.prev {
			indices = append(indices, s.picked...)
		}
	}
	// Reconstructing across clusters loses the original order. Sorting pool
	// positions puts every parent back before its children.
	// 跨簇回溯会打乱原有顺序。按入池序号排序后，父交易重新排在子交易之前。
	sort.Ints(indices)
	info.Policy = policy
	// Adding fees changes the reward amount but its fixed-width encoding keeps the
	// reserved byte count valid.
	// 计入手续费会改变奖励金额，但金额字段采用定长编码，预留的字节数仍然有效。
	info.Bytes = t.base.Size()
	info.Transactions = make([]ledger.Hash, 0, len(indices))
	for _, i := range indices {
		info.Fees += all[i].entry.Fee
		info.Bytes += all[i].cost
		info.Transactions = append(info.Transactions, all[i].id)
	}
	if err := ctx.Err(); err != nil {
		return nil, Preview{}, err
	}
	return indices, info, nil
}
