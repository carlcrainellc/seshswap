package wallet

// MoneroNodeStatus reports which Monero node the wallet is using. The launcher
// sets it when it runs its node switch (cmd/seshswap/xmrnodes.go); nil elsewhere.
var MoneroNodeStatus func() MoneroNodeInfo

// MoneroNodeInfo is /v1/status "moneroNode".
type MoneroNodeInfo struct {
	OK     bool   `json:"ok"`               // a node answers as a synced node on our network
	Node   string `json:"node,omitempty"`   // host of the node in use (no path, no login)
	Tried  int    `json:"tried"`            // how many nodes are on the list
	Detail string `json:"detail,omitempty"` // plain words when none answers
}

// MsgNoMoneroNode is what the page shows when none of the nodes answers.
const MsgNoMoneroNode = "Can't reach a Monero node right now. SeshSwap keeps trying the next one on its list every 20 seconds. XMR balances and swap progress catch up as soon as one answers; nothing is lost while you wait."
