// Package tui provides a keyboard-operated client for three local nodes.
//
// tui 包提供可用键盘操作的终端客户端，支持三个本地节点。
package tui

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	tea "charm.land/bubbletea/v2"
	"utxochain/internal/ledger"
	"utxochain/internal/node"
	"utxochain/internal/wallet"
)

type model struct {
	ctx                context.Context
	endpoints          []string
	clients            []node.Client
	index, gen         int
	status             *node.Status
	offline            string
	walletDir, address string
	page               string
	fields             [4]string
	field              int
	busy               bool
	notice             string
	preview            string
	retry              ledger.Hash
}
type tick int
type statusMsg struct {
	gen    int
	status node.Status
	err    error
}
type actionMsg struct {
	message, preview string
	err              error
	id               ledger.Hash
}

// Run assigns the three endpoints to keys 1 through 3 in the supplied order.
// Switching nodes keeps the same local wallet directory.
//
// Run 按传入顺序将三个节点分配给按键 1 至 3。切换节点时继续使用同一个本地钱包目录。
func Run(ctx context.Context, endpoints []string, dir, address string) error {
	if len(endpoints) != 3 {
		return fmt.Errorf("supply three node addresses")
	}
	if address != "" && !ledger.ValidAddress(address) {
		return fmt.Errorf("invalid wallet address")
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	m := model{ctx: ctx, endpoints: slices.Clone(endpoints), walletDir: dir, address: address}
	for _, v := range endpoints {
		c, err := node.Dial(v)
		if err != nil {
			return err
		}
		m.clients = append(m.clients, c)
	}
	_, err := tea.NewProgram(m, tea.WithContext(ctx)).Run()
	return err
}
func (m model) poll() tea.Msg {
	v, err := m.clients[m.index].Status(m.ctx)
	return statusMsg{m.gen, v, err}
}
func (m model) Init() tea.Cmd { return m.poll }
func (m model) action(kind string) tea.Cmd {
	return func() tea.Msg {
		client := m.clients[m.index]
		q := node.MineRequest{Address: m.address, Policy: "cluster", Capacity: ledger.MaxBlockBytes}
		switch kind {
		case "mine":
			return actionMsg{message: "已启动后台挖矿", err: client.Mine(m.ctx, q)}
		case "preview":
			p, err := client.Preview(m.ctx, q)
			if err != nil {
				return actionMsg{err: err}
			}
			var s strings.Builder
			fmt.Fprintf(&s, "策略 %s   交易 %d 笔   手续费 %d   区块 %d 字节\n", p.Policy, len(p.Transactions), p.Fees, p.Bytes)
			for i, h := range p.Transactions {
				if i == 8 {
					fmt.Fprintf(&s, "另有 %d 笔，完整列表见 block preview。", len(p.Transactions)-i)
					break
				}
				fmt.Fprintf(&s, "  %d  %s\n", i+1, h)
			}
			return actionMsg{preview: s.String()}
		default:
			amount, e := strconv.ParseInt(m.fields[2], 10, 64)
			if e != nil {
				return actionMsg{err: e}
			}
			fee, e := strconv.ParseInt(m.fields[3], 10, 64)
			if e != nil {
				return actionMsg{err: e}
			}
			p := wallet.Payment{From: m.fields[0], To: m.fields[1], Amount: amount, Fee: fee}
			id, e := client.Submit(m.ctx, m.walletDir, p, m.retry)
			return actionMsg{message: "已提交 " + id.String(), err: e, id: id}
		}
	}
}
func (m *model) insert(s string) {
	room := 96 - len(m.fields[m.field])
	if room <= 0 {
		return
	}
	for _, r := range s {
		if r > 127 || !unicode.IsPrint(r) {
			continue
		}
		if room == 0 {
			break
		}
		m.fields[m.field] += string(r)
		room--
	}
}
func (m model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch v := msg.(type) {
	case statusMsg:
		// The previous node can reply after a switch. Ignore that generation so its
		// reply cannot overwrite the current node or schedule another poll.
		// 切换节点后，旧节点的响应可能才到达。丢弃旧轮次的消息，
		// 避免覆盖当前节点状态或重复启动轮询。
		if v.gen != m.gen {
			return m, nil
		}
		if v.err != nil {
			m.status = nil
			m.offline = v.err.Error()
		} else {
			m.status = &v.status
			m.offline = ""
		}
		gen := m.gen
		return m, tea.Tick(time.Second, func(time.Time) tea.Msg { return tick(gen) })
	case tick:
		if int(v) == m.gen {
			return m, m.poll
		}
	case actionMsg:
		m.busy = false
		if v.err != nil {
			m.notice = v.err.Error()
			if v.id != (ledger.Hash{}) {
				// Keep the original transaction ID so confirming a retry cannot
				// silently turn into a second payment.
				// 保留原交易编号，防止用户确认重试时无意中又发起一笔付款。
				m.retry = v.id
				m.notice = "请核对原交易 " + v.id.String() + "\n" + m.notice
			}
			return m, nil
		}
		m.retry = ledger.Hash{}
		m.notice = v.message
		if v.preview != "" {
			m.preview = v.preview
			m.page = "preview"
		} else {
			m.page = ""
		}
	case tea.PasteMsg:
		if m.page == "send" && !m.busy {
			m.insert(v.Content)
		}
	case tea.KeyPressMsg:
		key := v.String()
		if key == "ctrl+c" {
			return m, tea.Quit
		}
		if m.busy {
			return m, nil
		}
		if m.page == "confirm" {
			switch key {
			case "esc":
				if m.retry != (ledger.Hash{}) {
					m.retry = ledger.Hash{}
					m.page = ""
				} else {
					m.page = "send"
				}
			case "enter":
				m.busy = true
				return m, m.action("send")
			}
			return m, nil
		}
		if m.page == "send" {
			switch key {
			case "esc":
				m.page = ""
			case "tab", "down":
				m.field = (m.field + 1) % len(m.fields)
			case "shift+tab", "up":
				m.field = (m.field + len(m.fields) - 1) % len(m.fields)
			case "backspace":
				f := m.fields[m.field]
				if len(f) > 0 {
					m.fields[m.field] = f[:len(f)-1]
				}
			case "enter":
				if m.field < 3 {
					m.field++
				} else {
					amount, ea := strconv.ParseInt(m.fields[2], 10, 64)
					fee, ef := strconv.ParseInt(m.fields[3], 10, 64)
					if !ledger.ValidAddress(m.fields[0]) || !ledger.ValidAddress(m.fields[1]) || ea != nil || ef != nil || amount <= 0 || fee < 0 {
						m.notice = "请检查地址、金额和手续费"
					} else {
						m.page = "confirm"
						m.notice = ""
					}
				}
			default:
				m.insert(v.Text)
			}
			return m, nil
		}
		if m.page == "preview" {
			if key == "esc" || key == "q" {
				m.page = ""
			}
			return m, nil
		}
		switch key {
		case "q":
			return m, tea.Quit
		case "1", "2", "3":
			m.index = int(key[0] - '1')
			m.gen++
			m.status = nil
			m.offline = ""
			m.notice = ""
			return m, m.poll
		case "t":
			m.page = "send"
			m.field = 0
			m.fields = [4]string{m.address, "", "", "1"}
			m.notice = ""
		case "p", "m":
			if m.address == "" {
				m.notice = "请用 tui --address 指定奖励地址（wallet new 可创建）"
				return m, nil
			}
			m.busy = true
			m.notice = ""
			if key == "p" {
				return m, m.action("preview")
			}
			return m, m.action("mine")
		}
	}
	return m, nil
}
func (m model) View() tea.View {
	var s strings.Builder
	fmt.Fprintf(&s, "UTXOChain   节点 %c   %s\n\n", 'A'+rune(m.index), m.endpoints[m.index])
	if m.status == nil {
		if m.offline != "" {
			s.WriteString("离线   高度 —   待确认 —\n")
		} else {
			s.WriteString("连接中…\n")
		}
	} else {
		miner := "空闲"
		if m.status.Mining {
			miner = "进行中"
		}
		fmt.Fprintf(&s, "高度 %d   待确认 %d   挖矿 %s\n链头 %s\n", m.status.Height, m.status.Pending, miner, m.status.Tip)
		if m.status.LastMiningError != "" {
			fmt.Fprintln(&s, "挖矿失败", m.status.LastMiningError)
		}
	}
	s.WriteString("\n")
	switch m.page {
	case "send":
		for i, label := range []string{"付款地址", "收款地址", "金额", "手续费"} {
			cursor := " "
			if m.field == i {
				cursor = ">"
			}
			fmt.Fprintf(&s, "%s %s  %s\n", cursor, label, m.fields[i])
		}
		s.WriteString("Tab 切换字段   Enter 下一步   Esc 返回\n")
	case "confirm":
		fmt.Fprintf(&s, "从 %s\n向 %s\n转账 %s，手续费 %s。\n", m.fields[0], m.fields[1], m.fields[2], m.fields[3])
		if m.retry != (ledger.Hash{}) {
			s.WriteString("提交结果待确认   Enter 查询状态，必要时重发原交易   Esc 返回首页\n")
		} else {
			s.WriteString("Enter 确认并签名   Esc 返回编辑\n")
		}
	case "preview":
		s.WriteString("候选区块（按打包顺序）\n" + m.preview + "\nEsc 返回\n")
	default:
		if m.address != "" {
			fmt.Fprintln(&s, "操作地址", m.address)
		}
		s.WriteString("1/2/3 切换节点   t 转账   p 预览   m 挖矿   q 退出\n")
	}
	if m.busy {
		s.WriteString("\n处理中…")
	} else if m.notice != "" {
		fmt.Fprintln(&s, "\n"+m.notice)
	}
	view := tea.NewView(s.String())
	view.AltScreen = true
	return view
}
