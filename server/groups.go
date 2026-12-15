package main

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
)

// 联单：N:M 关系的载体。
// 一个联单可以挂任意多个买进单 + 任意多个卖出单；
// 同一条记录也可以属于多个联单（例如一批货分几次卖，每次单独看利润）。
// 统计口径与全局一致：
//   销售额 = Σ卖单成交价（未扣费）
//   手续费 = Σ(软件服务费 + 无忧卖服务费)
//   运费   = Σ(买运费 + 卖运费)
//   货品成本 = Σ买单价（卖出单若已挂买进单，其 unit_cost 不再重复计）
//   净利润 = 销售额 − 货品成本 − 运费 − 手续费

type GroupStats struct {
	BuyCount   int     `json:"buy_count"`
	SellCount  int     `json:"sell_count"`
	Sales      float64 `json:"sales"`
	Net        float64 `json:"net"`
	Goods      float64 `json:"goods"`
	Shipping   float64 `json:"shipping"`
	Fee        float64 `json:"fee"`
	WuyouFee   float64 `json:"wuyou_fee"`
	Profit     float64 `json:"profit"`
	ProfitRate float64 `json:"profit_rate"`
	UnsoldCost float64 `json:"unsold_cost"` // 尚未卖出部分的买进占用
}

// 列表卡片只需要少量单据做预览；再多就是浪费流量。
const constListPreviewItems = 6

type LinkGroup struct {
	ID        int64           `json:"id"`
	Title     string          `json:"title"`
	Note      string          `json:"note"`
	SettledAt string          `json:"settled_at"`
	CreatedAt string          `json:"created_at"`
	UpdatedAt string          `json:"updated_at"`
	ItemIDs   []int64         `json:"item_ids"`
	Items     []Item          `json:"items"`
	Externals []GroupExternal `json:"externals"` // 只属于本联单的外部买入 / 卖出，不进明细
	Stats     GroupStats      `json:"stats"`
	// 列表瘦身模式（?lite=1）：items 只回前几条供卡片预览，
	// 详细单据进详情时再按 id 拉全量，避免上百张联单一次传几 MB。
	ItemsTotal     int  `json:"items_total,omitempty"`
	ItemsTruncated bool `json:"items_truncated,omitempty"`
}

// createGroupTables 创建联单、成员和外部成交表，并幂等补齐旧库缺失列。
func createGroupTables() error {
	q := `
CREATE TABLE IF NOT EXISTS link_groups (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    shop_id INTEGER NOT NULL DEFAULT 1,     -- 所属店铺；联单不允许跨店
    title TEXT NOT NULL DEFAULT '',
    note TEXT NOT NULL DEFAULT '',
    settled_at TEXT NOT NULL DEFAULT '',   -- 非空=已完结（存完结时间），只锁定联单对账，不整批释放未售库存
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS group_items (
    group_id INTEGER NOT NULL,
    item_id INTEGER NOT NULL,
    PRIMARY KEY (group_id, item_id)
);
CREATE INDEX IF NOT EXISTS idx_group_items_item ON group_items(item_id);
-- 外部成交：不在闲鱼成交的买卖（线下 / 其他平台 / 熟人）。
-- 只存在于联单内部，不写 items，所以绝不出现在明细列表、也不影响全局统计，
-- 但联单自己的销售额 / 货品成本 / 利润会把它算进去。
CREATE TABLE IF NOT EXISTS group_externals (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    group_id     INTEGER NOT NULL,
    shop_id      INTEGER NOT NULL DEFAULT 1,
    kind         TEXT NOT NULL DEFAULT 'sell',  -- sell=外部卖出 buy=外部买入
    product      TEXT NOT NULL DEFAULT '',
    amount       REAL NOT NULL DEFAULT 0,        -- 整单总价
    quantity     INTEGER NOT NULL DEFAULT 1,     -- 件数，仅记录
    counterparty TEXT NOT NULL DEFAULT '',       -- 买家/卖家 / 渠道
    deal_time    TEXT NOT NULL DEFAULT '',
    note         TEXT NOT NULL DEFAULT '',
    source       TEXT NOT NULL DEFAULT '',       -- 货物来源：自采 / 回收 / 寄卖 / 闲鱼
    created_at   TEXT NOT NULL,
    updated_at   TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_group_externals_group ON group_externals(group_id);
`
	if _, err := db.Exec(q); err != nil {
		return err
	}
	// 旧库升级：group_externals 是后加的表，老库没有 source 列。幂等补列。
	var srcCols int
	db.QueryRow("SELECT COUNT(*) FROM pragma_table_info('group_externals') WHERE name='source'").Scan(&srcCols)
	if srcCols == 0 {
		if _, err := db.Exec("ALTER TABLE group_externals ADD COLUMN source TEXT NOT NULL DEFAULT ''"); err != nil {
			return err
		}
	}
	return nil
}

// computeGroupStats 按联单成员与外部成交汇总销售额、货品成本、费用和利润。
func computeGroupStats(items []Item, exts []GroupExternal) GroupStats {
	var s GroupStats
	alloc := groupAllocForItems(items)
	for _, it := range items {
		feeAll := it.SellFee + it.SellWuyouFee
		s.Shipping += it.BuyShipping + it.SellShipping
		switch it.Kind {
		case "purchase":
			s.BuyCount++
			s.Goods += it.BuyPrice
			s.UnsoldCost += it.BuyPrice + it.BuyShipping
		case "sale":
			s.SellCount++
			s.Sales += it.SellPrice
			s.Net += it.SellNet
			s.Fee += feeAll
			s.WuyouFee += it.SellWuyouFee
			if !it.CostFree {
				qty := it.Quantity
				if qty < 1 {
					qty = 1
				}
				if it.UnitCost > 0 {
					s.UnsoldCost -= round2(it.UnitCost * float64(qty))
				} else if unit, ok := alloc[it.ID]; ok {
					s.UnsoldCost -= round2(unit * float64(qty))
				}
			}
		case "standalone":
			// 独立完整记录：买 / 卖两侧都在一条里
			s.BuyCount++
			s.SellCount++
			s.Goods += it.BuyPrice
			s.Sales += it.SellPrice
			s.Net += it.SellNet
			s.Fee += feeAll
			s.WuyouFee += it.SellWuyouFee
		}
	}
	// 外部成交没有平台服务费也没有运费，只在销售额 / 货品成本里各记一笔
	for _, e := range exts {
		if e.Kind == "buy" {
			s.BuyCount++
			s.Goods += e.Amount
			s.UnsoldCost += e.Amount
		} else {
			s.SellCount++
			s.Sales += e.Amount
			s.Net += e.Amount
		}
	}
	if s.UnsoldCost < 0 {
		s.UnsoldCost = 0
	}
	s.Sales = round2(s.Sales)
	s.Net = round2(s.Net)
	s.Goods = round2(s.Goods)
	s.Shipping = round2(s.Shipping)
	s.Fee = round2(s.Fee)
	s.WuyouFee = round2(s.WuyouFee)
	s.UnsoldCost = round2(s.UnsoldCost)
	s.Profit = round2(s.Sales - s.Goods - s.Shipping - s.Fee)
	if s.Sales > 0 {
		s.ProfitRate = round2(s.Profit / s.Sales * 100)
	}
	return s
}

// loadGroupItems 取联单内商品。带 shop_id 是最后一道防线：
// 若历史脏数据把别家商品挂进了本店联单，也不会在此泄漏出来。
func loadGroupItems(groupID int64, shopID int64) ([]Item, []int64, error) {
	rows, err := db.Query(`SELECT `+itemCols+` FROM items
        WHERE id IN (SELECT item_id FROM group_items WHERE group_id=?) AND shop_id=?
        ORDER BY COALESCE(NULLIF(sell_time,''), NULLIF(buy_time,''), '') DESC, id DESC`, groupID, shopID)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	items := []Item{}
	ids := []int64{}
	for rows.Next() {
		it, e := scanItem(rows)
		if e == nil {
			items = append(items, it)
			ids = append(ids, it.ID)
		}
	}
	return items, ids, nil
}

// hydrateGroup 为联单补充本店成员、外部成交和按统一口径计算的统计。
func hydrateGroup(g *LinkGroup, shopID int64) {
	items, ids, err := loadGroupItems(g.ID, shopID)
	if err != nil {
		return
	}
	g.Items = items
	g.ItemIDs = ids
	g.Externals = loadGroupExternals(g.ID, shopID)
	g.Stats = computeGroupStats(items, g.Externals)
}

// loadLinkGroup 按联单编号和店铺读取基础信息，再补齐成员与统计。
func loadLinkGroup(id, sid int64) (LinkGroup, error) {
	var g LinkGroup
	err := db.QueryRow("SELECT id,title,note,settled_at,created_at,updated_at FROM link_groups WHERE id=? AND shop_id=?", id, sid).
		Scan(&g.ID, &g.Title, &g.Note, &g.SettledAt, &g.CreatedAt, &g.UpdatedAt)
	if err != nil {
		return g, err
	}
	hydrateGroup(&g, sid)
	return g, nil
}

// writeGroupConflict 返回 409，并携带数据库中的最新联单供前端重新合并。
func writeGroupConflict(w http.ResponseWriter, id, sid int64) {
	g, err := loadLinkGroup(id, sid)
	if err != nil {
		writeError(w, http.StatusNotFound, "联单不存在")
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusConflict)
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"error": "这张联单已被其他人修改，请载入最新内容后再保存",
		"code":  "conflict", "current": g,
	})
}

// fillGroupItemIDs 一次查询把本店所有联单的成员 id 填好（brief 模式用）。
// 逐单查询是 N+1：50 个联单就是 50 次往返，而这里恒定 1 次。
func fillGroupItemIDs(groups []LinkGroup, shopID int64) {
	if len(groups) == 0 {
		return
	}
	ix := make(map[int64]int, len(groups))
	for i := range groups {
		ix[groups[i].ID] = i
	}
	rows, err := db.Query(`SELECT gi.group_id, gi.item_id FROM group_items gi
        JOIN link_groups g ON g.id=gi.group_id WHERE g.shop_id=? ORDER BY gi.item_id`, shopID)
	if err != nil {
		return
	}
	defer rows.Close()
	for rows.Next() {
		var gid, iid int64
		if rows.Scan(&gid, &iid) != nil {
			continue
		}
		if i, ok := ix[gid]; ok {
			groups[i].ItemIDs = append(groups[i].ItemIDs, iid)
		}
	}
}

// GET /api/groups  列表（含统计）  POST /api/groups 创建
// ?brief=1 只返回 id / 标题 / 完结状态 / 成员 id：明细页和概览只需要这些来打「联单」
// 标签，没必要把每个联单的商品明细和统计都算一遍（那是 N 次查询 + N 次统计）。
func handleGroups(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case "GET":
		brief := r.URL.Query().Get("brief") == "1"
		rows, err := db.Query("SELECT id, title, note, settled_at, created_at, updated_at FROM link_groups WHERE shop_id=? ORDER BY id DESC", shopID(r))
		if err != nil {
			writeError(w, 500, "查询联单失败")
			return
		}
		out := []LinkGroup{}
		for rows.Next() {
			var g LinkGroup
			if rows.Scan(&g.ID, &g.Title, &g.Note, &g.SettledAt, &g.CreatedAt, &g.UpdatedAt) == nil {
				out = append(out, g)
			}
		}
		rows.Close() // 必须先关闭再 hydrate：SQLite 单连接池，嵌套查询会死锁
		if brief {
			fillGroupItemIDs(out, shopID(r))
			writeJSON(w, map[string]interface{}{"items": out, "brief": true})
			return
		}
		lite := r.URL.Query().Get("lite") == "1"
		hydrateGroups(out, shopID(r))
		for i := range out {
			if lite {
				out[i].ItemsTotal = len(out[i].Items)
				if constListPreviewItems < len(out[i].Items) {
					out[i].Items = out[i].Items[:constListPreviewItems]
					out[i].ItemsTruncated = true
				}
			}
		}
		writeJSON(w, map[string]interface{}{"items": out, "lite": lite})
	case "POST":
		var in struct {
			Title     string          `json:"title"`
			Note      string          `json:"note"`
			ItemIDs   []int64         `json:"item_ids"`
			Externals []GroupExternal `json:"externals"`     // 外部卖出
			ExtBuys   []GroupExternal `json:"externals_buy"` // 外部买入
		}
		if !decodeJSONBody(w, r, &in, maxNormalJSONBody) {
			return
		}
		in.Title = strings.TrimSpace(in.Title)
		if in.Title == "" {
			writeError(w, 400, "联单标题不能为空")
			return
		}
		ids := uniqueIDs(in.ItemIDs)
		if len(ids) == 0 && len(in.Externals) == 0 && len(in.ExtBuys) == 0 {
			writeError(w, 400, "请至少选择一条买单或卖单")
			return
		}
		ts := nowStr()
		tx, err := db.Begin()
		if err != nil {
			writeError(w, 500, "开启事务失败")
			return
		}
		defer tx.Rollback()
		id, err := createGroupTx(tx, shopID(r), in.Title, in.Note, ts)
		if err != nil {
			writeServerError(w, "创建", err)
			return
		}
		// 外部成交只写 group_externals，不产生明细记录
		if err := saveGroupExternalsTx(tx, id, shopID(r), in.Externals, "sell"); err != nil {
			writeServerError(w, "保存外部卖出", err)
			return
		}
		if err := saveGroupExternalsTx(tx, id, shopID(r), in.ExtBuys, "buy"); err != nil {
			writeServerError(w, "保存外部买入", err)
			return
		}
		if err := setGroupItemsTx(tx, id, ids, shopID(r)); err != nil {
			writeServerError(w, "关联记录", err)
			return
		}
		if err := tx.Commit(); err != nil {
			writeServerError(w, "提交", err)
			return
		}
		mergeAfterMutation(shopID(r))
		id = resolveGroupAfterMerge(id, ids, shopID(r))
		var g LinkGroup
		db.QueryRow("SELECT id,title,note,settled_at,created_at,updated_at FROM link_groups WHERE id=? AND shop_id=?", id, shopID(r)).
			Scan(&g.ID, &g.Title, &g.Note, &g.SettledAt, &g.CreatedAt, &g.UpdatedAt)
		hydrateGroup(&g, shopID(r))
		writeJSON(w, g)
	default:
		writeError(w, 405, "method not allowed")
	}
}

// uniqueIDs 过滤非正数编号、去除重复项，并将批量上限限制为 200 条。
func uniqueIDs(ids []int64) []int64 {
	seen := map[int64]bool{}
	out := []int64{}
	for _, id := range ids {
		if id > 0 && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	if len(out) > 200 {
		out = out[:200]
	}
	return out
}

// ensureGroupInShopTx 在事务内确认联单存在且属于当前店铺。
func ensureGroupInShopTx(tx *sql.Tx, groupID, shopID int64) error {
	var n int
	if err := tx.QueryRow("SELECT COUNT(*) FROM link_groups WHERE id=? AND shop_id=?", groupID, shopID).Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		return fmt.Errorf("联单 %d 不存在", groupID)
	}
	return nil
}

// setGroupItemsTx 在调用方事务内重建联单成员。
// 只允许关联本店记录，跨店 id 会被静默忽略。
func setGroupItemsTx(tx *sql.Tx, groupID int64, ids []int64, shopID int64) error {
	if err := ensureGroupInShopTx(tx, groupID, shopID); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM group_items
        WHERE group_id=? AND group_id IN (SELECT id FROM link_groups WHERE shop_id=?)`,
		groupID, shopID); err != nil {
		return err
	}
	for _, id := range ids {
		// 只关联真实存在的记录，忽略脏 id
		var n int
		if err := tx.QueryRow("SELECT COUNT(*) FROM items WHERE id=? AND shop_id=?", id, shopID).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			if _, err := tx.Exec("INSERT OR IGNORE INTO group_items(group_id, item_id) VALUES(?,?)", groupID, id); err != nil {
				return err
			}
		}
	}
	return nil
}

// setGroupItems 在独立事务中重建联单成员，并忽略不存在或属于其它店铺的记录。
func setGroupItems(groupID int64, ids []int64, shopID int64) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := setGroupItemsTx(tx, groupID, ids, shopID); err != nil {
		return err
	}
	return tx.Commit()
}

// GroupExternal 联单里手工补的「外部成交」：不在闲鱼成交、没有订单号，
// 但钱确实进出了（线下、其他平台、熟人转让都算）。
//
//	Kind=sell  外部卖出（进联单销售额）
//	Kind=buy   外部买入（进联单货品成本 / 在库占用）
//
// 关键点：它只存在 group_externals 表里，**不写 items**，
// 所以绝不出现在明细列表里，也不参与全局统计——只在本联单的账里生效。
type GroupExternal struct {
	ID           int64   `json:"id"`
	Kind         string  `json:"kind"`         // buy | sell
	Product      string  `json:"product"`      // 商品 / 说明
	Amount       float64 `json:"amount"`       // 整单总价（卖出=卖价，买入=买价）
	Quantity     int     `json:"quantity"`     // 件数，仅记录与展示，不参与金额计算
	Counterparty string  `json:"counterparty"` // 买家 / 卖家 / 渠道，选填
	Time         string  `json:"time"`         // 成交时间，空=当前时间
	Note         string  `json:"note"`         // 备注，选填
	Source       string  `json:"source"`       // 货物来源：自采 / 回收 / 寄卖 / 闲鱼
}

// 货物来源固定为这几种，空值按「未标注」处理，避免前端传进来的杂字符串进库。
// 兼容用户常说的「寄售 / 代买」，入库时统一成寄卖 / 代采，统计只认一套口径。
var validSources = map[string]bool{"自采": true, "回收": true, "寄卖": true, "代采": true, "闲鱼": true}

// normSource 将历史来源别名统一为标准值，未知来源返回空串。
func normSource(v string) string {
	v = strings.TrimSpace(v)
	switch v {
	case "寄售":
		return "寄卖"
	case "代买":
		return "代采"
	}
	if validSources[v] {
		return v
	}
	return ""
}

// loadGroupItemsBulk 一次取回多张联单的成员明细，按组号分桶。
//
// 为什么需要：统计附加接口要把「最近一年已完结联单」全部按联单口径算一遍利润，
// 原来对每个联单各发两条查询（成员 + 外部成交），上千个联单就是两千次往返；
// 批量版把查询次数压到固定 3 条，与联单数量无关。
//
// 排序口径与 loadGroupItems 完全一致（交易时间降序、id 降序），
// 组内顺序不变，因此 computeGroupStats 的结果也逐字一致。
func loadGroupItemsBulk(groupIDs []int64, shopID int64) (map[int64][]Item, error) {
	out := make(map[int64][]Item, len(groupIDs))
	if len(groupIDs) == 0 {
		return out, nil
	}
	// 先取「组号 -> 明细号」映射，再按明细号批量读 items：
	// 这样仍然只走一次 items 查询，且能保住每张联单自己的成员集合。
	pairs, err := queryGroupItemPairs(groupIDs, shopID)
	if err != nil {
		return nil, err
	}
	if len(pairs) == 0 {
		return out, nil
	}
	ids := make([]int64, 0, len(pairs))
	seen := make(map[int64]bool, len(pairs))
	for _, p := range pairs {
		if !seen[p.itemID] {
			seen[p.itemID] = true
			ids = append(ids, p.itemID)
		}
	}
	items, err := loadItemsByIDs(ids, shopID)
	if err != nil {
		return nil, err
	}
	// 组内排序：与 loadGroupItems 的 ORDER BY 一致。
	for _, p := range pairs {
		if it, ok := items[p.itemID]; ok {
			out[p.groupID] = append(out[p.groupID], it)
		}
	}
	for gid := range out {
		sortItemsByDealTimeDesc(out[gid])
	}
	return out, nil
}

// groupItemPair 是「联单 - 明细」的一条关联。
type groupItemPair struct {
	groupID int64
	itemID  int64
}

// queryGroupItemPairs 取回这些联单的所有成员关联，顺序确定（组号、明细号升序）。
//
// 必须 JOIN link_groups 校验 shop_id：group_items 本身没有 shop_id，
// 只按 group_id 取成员时，一旦调用方传进别家店的联单号就会跨店读数据。
func queryGroupItemPairs(groupIDs []int64, shopID int64) ([]groupItemPair, error) {
	marks := strings.TrimSuffix(strings.Repeat("?,", len(groupIDs)), ",")
	args := make([]interface{}, 0, len(groupIDs)+1)
	for _, id := range groupIDs {
		args = append(args, id)
	}
	args = append(args, shopID)
	// #nosec G201 -- 占位符数量由 len(groupIDs) 决定，值全部走绑定参数。
	rows, err := db.Query(`SELECT gi.group_id, gi.item_id FROM group_items gi
        JOIN link_groups g ON g.id=gi.group_id
        WHERE gi.group_id IN (`+marks+`) AND g.shop_id=?
        ORDER BY gi.group_id, gi.item_id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]groupItemPair, 0, len(groupIDs))
	for rows.Next() {
		var p groupItemPair
		if rows.Scan(&p.groupID, &p.itemID) == nil {
			out = append(out, p)
		}
	}
	return out, rows.Err()
}

// loadItemsByIDs 按明细号批量读取，返回 id -> Item。
func loadItemsByIDs(ids []int64, shopID int64) (map[int64]Item, error) {
	out := make(map[int64]Item, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	marks := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
	args := make([]interface{}, 0, len(ids)+1)
	for _, id := range ids {
		args = append(args, id)
	}
	args = append(args, shopID)
	// #nosec G201 -- 占位符数量由 len(ids) 决定，值全部走绑定参数。
	rows, err := db.Query(`SELECT `+itemCols+` FROM items WHERE id IN (`+marks+`) AND shop_id=?`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		it, e := scanItem(rows)
		if e != nil {
			continue
		}
		out[it.ID] = it
	}
	return out, rows.Err()
}

// sortItemsByDealTimeDesc 与 loadGroupItems 的 ORDER BY 逐字对应：
// 卖出时间优先、买进时间兜底，再看 id。
func sortItemsByDealTimeDesc(items []Item) {
	sort.SliceStable(items, func(i, j int) bool {
		di := dealTimeOf(items[i])
		dj := dealTimeOf(items[j])
		if di != dj {
			return di > dj
		}
		return items[i].ID > items[j].ID
	})
}

func dealTimeOf(it Item) string {
	if it.SellTime != "" {
		return it.SellTime
	}
	return it.BuyTime
}

// loadGroupExternalsBulk 一次取回多张联单的外部成交，按组号分桶。
// 排序口径与 loadGroupExternals 一致（成交时间、id 升序）。
func loadGroupExternalsBulk(groupIDs []int64, shopID int64) (map[int64][]GroupExternal, error) {
	out := make(map[int64][]GroupExternal, len(groupIDs))
	if len(groupIDs) == 0 {
		return out, nil
	}
	marks := strings.TrimSuffix(strings.Repeat("?,", len(groupIDs)), ",")
	args := make([]interface{}, 0, len(groupIDs)+1)
	for _, id := range groupIDs {
		args = append(args, id)
	}
	args = append(args, shopID)
	// #nosec G201 -- 占位符数量由 len(groupIDs) 决定，值全部走绑定参数。
	rows, err := db.Query(`SELECT group_id, id, kind, product, amount, quantity, counterparty, deal_time, note, source
        FROM group_externals WHERE group_id IN (`+marks+`) AND shop_id=?
        ORDER BY group_id, deal_time, id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var gid int64
		var e GroupExternal
		if rows.Scan(&gid, &e.ID, &e.Kind, &e.Product, &e.Amount, &e.Quantity,
			&e.Counterparty, &e.Time, &e.Note, &e.Source) == nil {
			out[gid] = append(out[gid], e)
		}
	}
	return out, rows.Err()
}

// loadGroupExternals 按联单编号读取外部成交。
func loadGroupExternals(groupID, shopID int64) []GroupExternal {
	out := []GroupExternal{}
	rows, err := db.Query(`SELECT id, kind, product, amount, quantity, counterparty, deal_time, note, source
        FROM group_externals WHERE group_id=? AND shop_id=? ORDER BY deal_time, id`, groupID, shopID)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var e GroupExternal
		if rows.Scan(&e.ID, &e.Kind, &e.Product, &e.Amount, &e.Quantity,
			&e.Counterparty, &e.Time, &e.Note, &e.Source) == nil {
			out = append(out, e)
		}
	}
	return out
}

// saveGroupExternals 用编辑器提交的列表整体替换某一 kind 的外部成交。
// 这些行只活在 group_externals 里：不写 items、不进明细、不参与全局统计，
// 所以「整体替换」是安全的——删掉的只是本联单自己的备注级数据，不会动到任何单据。
func saveGroupExternalsTx(tx *sql.Tx, groupID, sid int64, list []GroupExternal, kind string) error {
	if kind != "buy" {
		kind = "sell"
	}
	if _, err := tx.Exec("DELETE FROM group_externals WHERE group_id=? AND shop_id=? AND kind=?", groupID, sid, kind); err != nil {
		return err
	}
	ts := nowStr()
	for _, e := range list {
		product := strings.TrimSpace(e.Product)
		if product == "" || e.Amount <= 0 {
			continue // 半填的行直接忽略，前端已校验
		}
		qty := e.Quantity
		if qty < 1 {
			qty = 1
		}
		when := strings.TrimSpace(e.Time)
		if when == "" {
			when = ts
		}
		if _, err := tx.Exec(`INSERT INTO group_externals
            (group_id, shop_id, kind, product, amount, quantity, counterparty, deal_time, note, source, created_at, updated_at)
            VALUES (?,?,?,?,?,?,?,?,?,?,?,?)`,
			groupID, sid, kind, product, round2(e.Amount), qty,
			strings.TrimSpace(e.Counterparty), when, strings.TrimSpace(e.Note),
			normSource(e.Source), ts, ts); err != nil {
			return err
		}
	}
	return nil
}

// saveGroupExternals 在独立事务中整体替换某类外部成交。
func saveGroupExternals(groupID, sid int64, list []GroupExternal, kind string) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := saveGroupExternalsTx(tx, groupID, sid, list, kind); err != nil {
		return err
	}
	return tx.Commit()
}

// createGroupTx 在调用方事务内插入联单并返回新编号。
func createGroupTx(tx *sql.Tx, shopID int64, title, note, ts string) (int64, error) {
	res, err := tx.Exec("INSERT INTO link_groups(shop_id, title, note, created_at, updated_at) VALUES(?,?,?,?,?)",
		shopID, title, note, ts, ts)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// mergeGroupsTx 把一组联单并入 target。成员、外部成交、标题和旧联单删除
// 都在同一事务里完成，任何一步失败都会整体回滚。
func mergeGroupsTx(tx *sql.Tx, target int64, sources, ids []int64, shopID int64, newTitle string) error {
	if err := ensureGroupInShopTx(tx, target, shopID); err != nil {
		return err
	}
	for _, sourceID := range sources {
		if sourceID == target {
			continue
		}
		if err := ensureGroupInShopTx(tx, sourceID, shopID); err != nil {
			return err
		}
	}
	if err := setGroupItemsTx(tx, target, ids, shopID); err != nil {
		return err
	}
	for _, sourceID := range sources {
		if sourceID == target {
			continue
		}
		if _, err := tx.Exec("UPDATE group_externals SET group_id=? WHERE group_id=? AND shop_id=?", target, sourceID, shopID); err != nil {
			return err
		}
		if _, err := tx.Exec(`DELETE FROM group_items
            WHERE group_id=? AND group_id IN (SELECT id FROM link_groups WHERE shop_id=?)`,
			sourceID, shopID); err != nil {
			return err
		}
		res, err := tx.Exec("DELETE FROM link_groups WHERE id=? AND shop_id=?", sourceID, shopID)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n != 1 {
			return fmt.Errorf("联单 %d 删除失败", sourceID)
		}
	}
	ts := versionStr()
	var res sql.Result
	var err error
	if newTitle != "" {
		res, err = tx.Exec("UPDATE link_groups SET title=?, updated_at=? WHERE id=? AND shop_id=?", newTitle, ts, target, shopID)
	} else {
		res, err = tx.Exec("UPDATE link_groups SET updated_at=? WHERE id=? AND shop_id=?", ts, target, shopID)
	}
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n != 1 {
		return fmt.Errorf("联单 %d 更新失败", target)
	}
	return nil
}

// resolveGroupAfterMerge 自动合并可能把刚建/刚改的联单并进另一张，
// 这时原 id 已经不存在了。返回真正活下来的那个 id，避免前端拿着死 id 继续编辑
// （表现就是「保存后候选列表空了、点了没反应」）。
func resolveGroupAfterMerge(id int64, ids []int64, shop int64) int64 {
	var n int
	db.QueryRow("SELECT COUNT(*) FROM link_groups WHERE id=? AND shop_id=?", id, shop).Scan(&n)
	if n > 0 {
		return id
	}
	for _, iid := range ids {
		var gid int64
		if db.QueryRow(`SELECT gi.group_id FROM group_items gi
            JOIN link_groups g ON g.id=gi.group_id
            WHERE gi.item_id=? AND g.shop_id=? ORDER BY g.id LIMIT 1`, iid, shop).Scan(&gid) == nil {
			return gid
		}
	}
	return id
}

// /api/groups/{id}        GET 详情 / PUT 修改 / DELETE 删除
// /api/groups/{id}/settle POST 完结 / 重开（{settled:bool}，缺省则切换）
func handleGroupByID(w http.ResponseWriter, r *http.Request) {
	raw := strings.TrimPrefix(r.URL.Path, "/api/groups/")
	// 完结子路由
	if strings.HasSuffix(raw, "/settle") {
		idStr := strings.TrimSuffix(raw, "/settle")
		id, err := strconv.ParseInt(idStr, 10, 64)
		if err != nil {
			writeError(w, 400, "无效 id")
			return
		}
		handleGroupSettle(w, r, id)
		return
	}
	// 外部成交子路由：只存 / 只改这一块，不用整单保存
	if strings.HasSuffix(raw, "/externals") {
		idStr := strings.TrimSuffix(raw, "/externals")
		id, err := strconv.ParseInt(idStr, 10, 64)
		if err != nil {
			writeError(w, 400, "无效 id")
			return
		}
		handleGroupExternalsSave(w, r, id)
		return
	}
	// 加入成员子路由：明细里「加入联单」用它追加，不需要整单覆盖
	if strings.HasSuffix(raw, "/items") {
		idStr := strings.TrimSuffix(raw, "/items")
		id, err := strconv.ParseInt(idStr, 10, 64)
		if err != nil {
			writeError(w, 400, "无效 id")
			return
		}
		handleGroupItemsAdd(w, r, id)
		return
	}
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		writeError(w, 400, "无效 id")
		return
	}
	// 已完结的联单只能「重新开启」后再改：改标题/增减成员/删除都会让已对账的统计变样
	if r.Method == "PUT" || r.Method == "DELETE" {
		var title, settledAt string
		if db.QueryRow("SELECT title, settled_at FROM link_groups WHERE id=? AND shop_id=?", id, shopID(r)).
			Scan(&title, &settledAt) == nil && settledAt != "" {
			action := "修改"
			if r.Method == "DELETE" {
				action = "删除"
			}
			writeSettledBlock(w, title, action)
			return
		}
	}
	switch r.Method {
	case "GET":
		g, err := loadLinkGroup(id, shopID(r))
		if err != nil {
			writeError(w, 404, "联单不存在")
			return
		}
		writeJSON(w, g)
	case "PUT":
		var in struct {
			Title             string          `json:"title"`
			Note              string          `json:"note"`
			ItemIDs           []int64         `json:"item_ids"`
			Externals         []GroupExternal `json:"externals"`     // 外部卖出
			ExtBuys           []GroupExternal `json:"externals_buy"` // 外部买入
			ExpectedUpdatedAt string          `json:"expected_updated_at"`
		}
		if !decodeJSONBody(w, r, &in, maxNormalJSONBody) {
			return
		}
		in.Title = strings.TrimSpace(in.Title)
		if in.Title == "" {
			writeError(w, 400, "联单标题不能为空")
			return
		}
		ids := uniqueIDs(in.ItemIDs)
		if len(ids) == 0 && len(in.Externals) == 0 && len(in.ExtBuys) == 0 {
			writeError(w, 400, "请至少选择一条记录")
			return
		}
		tx, err := db.Begin()
		if err != nil {
			writeError(w, 500, "开启事务失败")
			return
		}
		defer tx.Rollback()
		var currentUpdatedAt string
		if err := tx.QueryRow("SELECT updated_at FROM link_groups WHERE id=? AND shop_id=?", id, shopID(r)).
			Scan(&currentUpdatedAt); err != nil {
			writeError(w, 404, "联单不存在")
			return
		}
		if in.ExpectedUpdatedAt != "" && in.ExpectedUpdatedAt != currentUpdatedAt {
			_ = tx.Rollback()
			writeGroupConflict(w, id, shopID(r))
			return
		}
		if _, err := tx.Exec("UPDATE link_groups SET title=?, note=?, updated_at=? WHERE id=? AND shop_id=?",
			in.Title, in.Note, versionStr(), id, shopID(r)); err != nil {
			writeServerError(w, "更新", err)
			return
		}
		// 先同步外部成交（可能新增 / 修改 / 删除），再重建成员表
		if err := saveGroupExternalsTx(tx, id, shopID(r), in.Externals, "sell"); err != nil {
			writeServerError(w, "保存外部卖出", err)
			return
		}
		if err := saveGroupExternalsTx(tx, id, shopID(r), in.ExtBuys, "buy"); err != nil {
			writeServerError(w, "保存外部买入", err)
			return
		}
		if err := setGroupItemsTx(tx, id, ids, shopID(r)); err != nil {
			writeServerError(w, "关联记录", err)
			return
		}
		if err := tx.Commit(); err != nil {
			writeServerError(w, "提交", err)
			return
		}
		setAudit(r, "修改联单", "group", id, "修改联单："+in.Title,
			map[string]interface{}{"item_ids": ids, "external_sales": len(in.Externals), "external_buys": len(in.ExtBuys)})
		mergeAfterMutation(shopID(r))
		id = resolveGroupAfterMerge(id, ids, shopID(r))
		g, _ := loadLinkGroup(id, shopID(r))
		writeJSON(w, g)
	case "DELETE":
		// 删除前取快照（独立查询，须在开启事务前完成，避免连接池里挂着 rows）
		token := snapshotGroupUndo("delete_group", id, shopID(r))
		tx, err := db.Begin()
		if err != nil {
			writeError(w, 500, "开启事务失败")
			return
		}
		if _, err := tx.Exec(`DELETE FROM group_items
            WHERE group_id=? AND group_id IN (SELECT id FROM link_groups WHERE shop_id=?)`,
			id, shopID(r)); err != nil {
			tx.Rollback()
			writeError(w, 500, "删除关联失败")
			return
		}
		// 外部成交只属于这个联单，联单一并带走
		if _, err := tx.Exec("DELETE FROM group_externals WHERE group_id=? AND shop_id=?", id, shopID(r)); err != nil {
			tx.Rollback()
			writeError(w, 500, "删除外部成交失败")
			return
		}
		if _, err := tx.Exec("DELETE FROM link_groups WHERE id=? AND shop_id=?", id, shopID(r)); err != nil {
			tx.Rollback()
			writeError(w, 500, "删除失败")
			return
		}
		if err := tx.Commit(); err != nil {
			writeError(w, 500, "提交失败")
			return
		}
		out := map[string]interface{}{"ok": true}
		if token != "" {
			out["undo_token"] = token
		}
		writeJSON(w, out)
	default:
		writeError(w, 405, "method not allowed")
	}
}

// POST /api/groups/{id}/externals  {kind:"sell"|"buy", items:[...]}
// 联单编辑器里「外部成交」两块的独立保存：只替换这一块，
// 不动标题、不动成员、也不动另一块。用户填完就能立刻落库，不必等整单保存。
func handleGroupExternalsSave(w http.ResponseWriter, r *http.Request, id int64) {
	if r.Method != "POST" {
		writeError(w, 405, "method not allowed")
		return
	}
	var in struct {
		Kind              string          `json:"kind"`
		Items             []GroupExternal `json:"items"`
		ExpectedUpdatedAt string          `json:"expected_updated_at"`
	}
	if !decodeJSONBody(w, r, &in, maxNormalJSONBody) {
		return
	}
	kind := "sell"
	if in.Kind == "buy" {
		kind = "buy"
	}
	tx, err := db.Begin()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "开启事务失败")
		return
	}
	defer tx.Rollback()
	var title, settledAt, currentUpdatedAt string
	if err := tx.QueryRow("SELECT title, settled_at, updated_at FROM link_groups WHERE id=? AND shop_id=?", id, shopID(r)).
		Scan(&title, &settledAt, &currentUpdatedAt); err != nil {
		writeError(w, 404, "联单不存在")
		return
	}
	if settledAt != "" {
		writeSettledBlock(w, title, "修改")
		return
	}
	if in.ExpectedUpdatedAt != "" && in.ExpectedUpdatedAt != currentUpdatedAt {
		_ = tx.Rollback()
		writeGroupConflict(w, id, shopID(r))
		return
	}
	if err := saveGroupExternalsTx(tx, id, shopID(r), in.Items, kind); err != nil {
		writeServerError(w, "保存", err)
		return
	}
	if _, err := tx.Exec("UPDATE link_groups SET updated_at=? WHERE id=? AND shop_id=?", versionStr(), id, shopID(r)); err != nil {
		writeServerError(w, "保存", err)
		return
	}
	if err := tx.Commit(); err != nil {
		writeServerError(w, "保存", err)
		return
	}
	setAudit(r, "保存外部成交", "group", id, title+" · 外部"+map[bool]string{true: "买入", false: "卖出"}[kind == "buy"],
		map[string]interface{}{"kind": kind, "count": len(in.Items)})
	g, err := loadLinkGroup(id, shopID(r))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "读取联单失败")
		return
	}
	writeJSON(w, g)
}

// POST /api/groups/{id}/items  {item_ids:[...]}：把记录追加进联单。
// 明细页的「加入联单」用它，幂等：已经在里面就跳过，不会覆盖别人刚改的成员。
func handleGroupItemsAdd(w http.ResponseWriter, r *http.Request, id int64) {
	if r.Method != "POST" {
		writeError(w, 405, "method not allowed")
		return
	}
	var in struct {
		ItemIDs []int64 `json:"item_ids"`
	}
	if !decodeJSONBody(w, r, &in, maxNormalJSONBody) {
		return
	}
	ids := uniqueIDs(in.ItemIDs)
	if len(ids) == 0 {
		writeError(w, 400, "请选择要加入的记录")
		return
	}
	var title, settledAt string
	if err := db.QueryRow("SELECT title, settled_at FROM link_groups WHERE id=? AND shop_id=?", id, shopID(r)).
		Scan(&title, &settledAt); err != nil {
		writeError(w, 404, "联单不存在")
		return
	}
	if settledAt != "" {
		writeSettledBlock(w, title, "加入记录")
		return
	}
	added := 0
	cleared := 0 // 原本单独完结、被转入本联单的记录数
	for _, iid := range ids {
		// 一条记录只能属于一张联单：已在别处的，明确告知而不是悄悄合并
		var otherID int64
		var otherTitle string
		if db.QueryRow(`SELECT g.id, g.title FROM group_items gi
            JOIN link_groups g ON g.id=gi.group_id
            WHERE gi.item_id=? AND g.shop_id=? AND g.id<>? LIMIT 1`,
			iid, shopID(r), id).Scan(&otherID, &otherTitle) == nil {
			writeError(w, 400, "「"+otherTitle+"」里已经有这条记录了，请先在那边移出再加入")
			return
		}
		var product, discarded, settled string
		if err := db.QueryRow("SELECT product, COALESCE(discarded_at,''), COALESCE(settled_at,'') FROM items WHERE id=? AND shop_id=?",
			iid, shopID(r)).Scan(&product, &discarded, &settled); err != nil {
			continue // 不存在或别家店铺：静默跳过，不泄漏
		}
		if discarded != "" {
			writeError(w, 400, "「"+product+"」已弃单，不能加入联单")
			return
		}
		// 已单独完结的记录也能加进联单：加进来之后完结状态改由联单决定，
		// 所以把单品完结时间清掉，避免「既单独完结、又在联单里」两套口径打架。
		if settled != "" {
			if _, err := db.Exec("UPDATE items SET settled_at='', updated_at=? WHERE id=? AND shop_id=?",
				nowStr(), iid, shopID(r)); err != nil {
				writeError(w, 500, "「"+product+"」转入联单失败")
				return
			}
			cleared++
		}
		res, err := db.Exec("INSERT OR IGNORE INTO group_items(group_id, item_id) VALUES(?,?)", id, iid)
		if err != nil {
			writeServerError(w, "加入", err)
			return
		}
		if n, _ := res.RowsAffected(); n > 0 {
			added++
		}
	}
	if added > 0 {
		db.Exec("UPDATE link_groups SET updated_at=? WHERE id=? AND shop_id=?", nowStr(), id, shopID(r))
		mergeAfterMutation(shopID(r))
	}
	var g LinkGroup
	db.QueryRow("SELECT id,title,note,settled_at,created_at,updated_at FROM link_groups WHERE id=? AND shop_id=?", id, shopID(r)).
		Scan(&g.ID, &g.Title, &g.Note, &g.SettledAt, &g.CreatedAt, &g.UpdatedAt)
	hydrateGroup(&g, shopID(r))
	writeJSON(w, map[string]interface{}{"ok": true, "added": added, "cleared": cleared, "group": g})
}

// candidateRow 是联单候选的一条结果：记录本身 + 匹配得分 + 命中原因。
type candidateRow struct {
	Item   Item    `json:"item"`
	Score  float64 `json:"score"`
	Reason string  `json:"reason"`
}

// candidateTopN 在「按 SQL 顺序逐条流过」的前提下维护得分最高的前 N 条。
//
// 为什么要它：候选接口只返回 60 条，但早期实现会把整店上万条记录全部读进内存、
// 全部打分、再 sort.SliceStable 全量排序后截断——搜索框每敲一个字就付一次全表成本。
// 这里改为流式扫描 + 有界插入，内存和排序成本都只与 N 有关。
//
// 等价性：稳定排序按 Score 降序、同分保持扫描顺序，等价于按（Score 降序，seq 升序）排。
// 因此同分时**不替换**（保留先到的）、插入顺序由 seq 兜底，结果与原来的
// sort.SliceStable 完全一致——这一点由 candidates 的差分测试锁定。
type candidateTopN struct {
	limit int
	rows  []candidateRow
	seqs  []int
}

func newCandidateTopN(limit int) *candidateTopN {
	return &candidateTopN{limit: limit}
}

// push 尝试把一条候选放进前 N 名。
func (t *candidateTopN) push(c candidateRow, seq int) {
	if len(t.rows) < t.limit {
		t.rows = append(t.rows, c)
		t.seqs = append(t.seqs, seq)
		return
	}
	// 找到当前最弱的一条：分数最低；同分时取扫描顺序最靠后的，
	// 这样「同分先到先得」的语义不会因为替换被破坏。
	worst := 0
	for i := 1; i < len(t.rows); i++ {
		if t.rows[i].Score < t.rows[worst].Score ||
			(t.rows[i].Score == t.rows[worst].Score && t.seqs[i] > t.seqs[worst]) {
			worst = i
		}
	}
	if c.Score > t.rows[worst].Score {
		t.rows[worst] = c
		t.seqs[worst] = seq
	}
}

// result 返回按「得分降序、同分按扫描顺序」排好的前 N 条。
func (t *candidateTopN) result() []candidateRow {
	idx := make([]int, len(t.rows))
	for i := range idx {
		idx[i] = i
	}
	sort.SliceStable(idx, func(a, b int) bool {
		x, y := idx[a], idx[b]
		if t.rows[x].Score != t.rows[y].Score {
			return t.rows[x].Score > t.rows[y].Score
		}
		return t.seqs[x] < t.seqs[y]
	})
	out := make([]candidateRow, 0, len(idx))
	for _, i := range idx {
		out = append(out, t.rows[i])
	}
	return out
}

// candidateFilter 把「候选资格」全部下推到 SQL：
// 非弃单、未加入任何联单、且符合买卖侧过滤。
//
// 这里的判定必须与 Item.derive() 的 Kind 推导逐条对齐，否则会出现
// 「SQL 放行了、Go 端却当另一类过滤掉」的漏项：
//
//	hasBuy  = buy_price>0 OR buy_order_no<>'' OR buy_counterparty<>''
//	hasSell = sell_net>0 OR sell_price>0 OR sell_order_no<>'' OR sell_counterparty<>''
//	Kind=sale        : parent_id>0 OR (hasSell AND NOT hasBuy)
//	Kind=purchase    : parent_id=0 AND hasBuy AND NOT hasSell
//	Kind=standalone  : 其余（两侧都有 / 两侧都没有）
const (
	sqlHasBuy = `(buy_price>0 OR buy_order_no<>'' OR buy_counterparty<>'')`
	// #nosec G101 -- 这里拼的是 SQL 条件片段，不是凭据。
	sqlHasSell = `(sell_net>0 OR sell_price>0 OR sell_order_no<>'' OR sell_counterparty<>'')`
)

// candidateSideSQL 只做「买卖侧」过滤，条件全部落在本行字段上，
// 不产生跨表探测，因此可以安全地拼进每条查询。
//
// 判定必须与 Item.derive() 的 Kind 推导逐条对齐，否则会出现
// 「SQL 放行了、Go 端却当另一类过滤掉」的漏项：
//
//	hasBuy  = buy_price>0 OR buy_order_no<>'' OR buy_counterparty<>''
//	hasSell = sell_net>0 OR sell_price>0 OR sell_order_no<>'' OR sell_counterparty<>''
//	Kind=sale        : parent_id>0 OR (hasSell AND NOT hasBuy)
//	Kind=purchase    : parent_id=0 AND hasBuy AND NOT hasSell
//	Kind=standalone  : 其余（两侧都有 / 两侧都没有）
func candidateSideSQL(side string) string {
	switch side {
	case "buy":
		// 排除卖单：parent_id>0 或（有卖无买）
		return ` AND NOT (parent_id>0 OR (` + sqlHasSell + ` AND NOT ` + sqlHasBuy + `))`
	case "sell":
		// 排除买进单
		return ` AND NOT (parent_id=0 AND ` + sqlHasBuy + ` AND NOT ` + sqlHasSell + `)`
	}
	return ""
}

// candidateEligibleSQL 返回候选资格条件（含店铺参数占位符之外的固定片段）。
// 调用方负责传入 shop_id 参数。
func candidateEligibleSQL(side string) string {
	where := `COALESCE(discarded_at,'')=''`
	// 已经进了任何联单的明细都不再是候选——不管那张联单有没有完结。
	// 一条记录被两张联单同时引用，成本会被算两次，用户明确要求「候选里不允许出现」。
	//
	// 写法必须让 SQLite 用 idx_group_items_item 按 item_id 探针，而不是从 link_groups 驱动：
	// 写成 `JOIN link_groups` 时执行计划是「每行候选 → 扫全店联单」，一万条明细要十几秒；
	// 拆成「先按 item_id 命中 group_items，再校验该组属于本店」后是同一条语义下的索引探针，
	// 实测同一份数据从 611ms 降到 2.4ms，候选行数完全一致（8000=8000）。
	where += ` AND NOT EXISTS (SELECT 1 FROM group_items gi WHERE gi.item_id=items.id
        AND EXISTS (SELECT 1 FROM link_groups g WHERE g.id=gi.group_id AND g.shop_id=?))`
	return where + candidateSideSQL(side)
}

// candidateHaystackSQL 拼出与 Go 端搜索完全对应的「可搜索文本」表达式。
// 顺序必须和原实现一致：商品名、买入订单号、卖出订单号、买入对方、卖出对方、备注，空格连接。
const candidateHaystackSQL = `(COALESCE(product,'')||' '||COALESCE(buy_order_no,'')||' '||` +
	`COALESCE(sell_order_no,'')||' '||COALESCE(buy_counterparty,'')||' '||` +
	`COALESCE(sell_counterparty,'')||' '||COALESCE(note,''))`

// candidateOrderBy 与早期实现逐字一致：卖出时间优先、买进时间兜底，再看 id。
const candidateOrderBy = ` ORDER BY COALESCE(NULLIF(sell_time,''), NULLIF(buy_time,''), '') DESC, id DESC`

// handleGroupCandidates 联单选记录的候选池。
// q=关键词（搜索商品/订单号/昵称）；similar=标题（按归一化商品名做相似度推荐）；
// side=buy|sell 过滤。返回轻量字段，前端多选秒开。
//
// 性能约定：只返回 60 条，所以**不该为这 60 条读整店数据**。
//   - 空搜索：资格过滤下推 SQL，直接取最近 60 条（得分都是 50，等价于原实现）
//   - 关键词：LIKE 先把范围缩小，再在 Go 端用完全相同的 Contains 复核
//   - 相似推荐：先用「长度窗口」剪枝（编辑距离的下界），再算真正的相似度
func handleGroupCandidates(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	similar := strings.TrimSpace(r.URL.Query().Get("similar"))
	side := r.URL.Query().Get("side")
	const limit = 60

	where := candidateEligibleSQL(side)

	// 空搜索：得分恒定、顺序由 SQL 决定，直接 LIMIT 即可。
	if q == "" && similar == "" {
		sqlStr := `SELECT ` + itemCols + ` FROM items WHERE shop_id=? AND ` + where + candidateOrderBy + ` LIMIT ?`
		rows, err := db.Query(sqlStr, shopID(r), shopID(r), limit)
		if err != nil {
			writeError(w, 500, "查询候选失败")
			return
		}
		defer rows.Close()
		out := []candidateRow{}
		for rows.Next() {
			it, e := scanItem(rows)
			if e != nil {
				continue
			}
			out = append(out, candidateRow{it, 50, "最近录入"})
		}
		writeJSON(w, map[string]interface{}{"items": out})
		return
	}

	// 关键词搜索：所有命中都是 100 分，因此「前 60 条命中」就是最终结果。
	if q != "" {
		items, err := searchCandidates(r, side, q, limit)
		if err != nil {
			writeError(w, 500, "查询候选失败")
			return
		}
		writeJSON(w, map[string]interface{}{"items": items})
		return
	}

	// 相似推荐：长度裁剪 + 逐个算真实相似度，再取前 60。
	out, err := similarCandidates(r, side, similar, limit)
	if err != nil {
		writeError(w, 500, "查询候选失败")
		return
	}
	writeJSON(w, map[string]interface{}{"items": out})
}

// searchCandidates 走「SQL 粗筛 + Go 复核 + 分页续取」。
//
// SQL 的 LIKE 只作为**超集**过滤器（ASCII 大小写不敏感，中文按字节比对），
// 真正的判定仍由与早期实现逐字相同的 strings.Contains 完成；
// 若复核丢掉了行，会继续取下一页，保证仍然返回满 60 条，
// 而不是「过滤后只剩 3 条」这种与原实现不一致的结果。
//
// 两阶段：先只读「能参与匹配的 7 个字段」判断命中，再只为命中的 60 条回读完整明细。
// 不再为整店数据解码 31 个字段（备注、附件这类长文本是主要开销）。
func searchCandidates(r *http.Request, side, q string, limit int) ([]candidateRow, error) {
	qlow := strings.ToLower(q)
	grouped, err := candidateGroupedSet(r)
	if err != nil {
		return nil, err
	}
	sideWhere := candidateSideSQL(side)
	// #nosec G201 -- LIKE 的值走绑定参数，只有固定片段拼进 SQL。
	sqlQ := `SELECT id, ` + candidateHaystackSQL + ` FROM items
        WHERE shop_id=? AND COALESCE(discarded_at,'')=''` + sideWhere +
		` AND (lower(` + candidateHaystackSQL + `) LIKE ? OR ` + candidateHaystackSQL + ` LIKE ?)` +
		candidateOrderBy + ` LIMIT ? OFFSET ?`
	// 原始写法也参与匹配：SQLite 的 lower() 只处理 ASCII，
	// 若关键词本身带非 ASCII 大小写，原串直接比对能兜住这种情况。
	lowPat := "%" + qlow + "%"
	rawPat := "%" + q + "%"

	ids := []int64{}
	const pageSize = 200
	for offset := 0; len(ids) < limit; {
		rows, err := db.Query(sqlQ, shopID(r), lowPat, rawPat, pageSize, offset)
		if err != nil {
			return nil, err
		}
		fetched := 0
		for rows.Next() {
			var id int64
			var hay string
			if e := rows.Scan(&id, &hay); e != nil {
				continue
			}
			fetched++
			if grouped[id] {
				continue
			}
			// SQL 的 LIKE 只是超集过滤，真正的判定仍以 Go 端为准。
			if !strings.Contains(strings.ToLower(hay), qlow) {
				continue
			}
			ids = append(ids, id)
			if len(ids) >= limit {
				break
			}
		}
		rows.Close()
		if fetched < pageSize || len(ids) >= limit {
			break
		}
		offset += fetched
	}

	hydrated, err := hydrateCandidates(ids)
	if err != nil {
		return nil, err
	}
	out := make([]candidateRow, 0, len(hydrated))
	for _, it := range hydrated {
		out = append(out, candidateRow{it, 100, "搜索命中"})
	}
	return out, nil
}

// candidateGroupedSet 一次性取出本店「已加入任何联单」的明细 id 集合。
//
// 为什么不用 SQL 里的 NOT EXISTS 逐行探针：那样每条候选都要做一次索引探测，
// 一万条明细就是一万次探测，实测相似搜索单次要 400ms 以上；
// 而本店的联单成员总数通常是明细的十分之一，一次查完放进 map 只要十几毫秒。
// 语义完全相同（都是「出现在本店任一联单里」），只是把逐行探测换成了集合查表。
func candidateGroupedSet(r *http.Request) (map[int64]bool, error) {
	rows, err := db.Query(`SELECT gi.item_id FROM group_items gi
        JOIN link_groups g ON g.id=gi.group_id WHERE g.shop_id=?`, shopID(r))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	set := make(map[int64]bool, 64)
	for rows.Next() {
		var id int64
		if rows.Scan(&id) == nil {
			set[id] = true
		}
	}
	return set, rows.Err()
}

// hydrateCandidates 按 ids 的顺序回读完整明细。
//
// 候选面板只显示 60 条，先算分再回读，可以避免为了 60 条结果去解码整店的
// 31 个字段（含备注、附件这类长文本），这是相似/关键词路径的主要开销来源。
func hydrateCandidates(ids []int64) ([]Item, error) {
	if len(ids) == 0 {
		return []Item{}, nil
	}
	marks := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
	args := make([]interface{}, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	// #nosec G201 -- 占位符数量由 len(ids) 决定，值全部走绑定参数。
	rows, err := db.Query(`SELECT `+itemCols+` FROM items WHERE id IN (`+marks+`)`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	byID := make(map[int64]Item, len(ids))
	for rows.Next() {
		it, e := scanItem(rows)
		if e != nil {
			continue
		}
		byID[it.ID] = it
	}
	out := make([]Item, 0, len(ids))
	for _, id := range ids {
		if it, ok := byID[id]; ok {
			out = append(out, it)
		}
	}
	return out, rows.Err()
}

// similarCandidates 按归一化商品名做相似度推荐。
//
// 关键剪枝：similarity = 1 - dist/max(len)，而 dist >= |la-lb|，
// 所以分数要 >= 0.55 就必须满足 0.55*la <= lb <= la/0.55。
// 这给出一个**只依赖长度**的必要条件，可以在 SQL 里先筛掉绝大多数行，
// 再对剩下的算编辑距离——结果与「对全部商品算一遍」严格一致。
//
// 三阶段（先算分、后取详情）：
//  1. 轻量读 id + product_norm，只够算分，不碰备注/附件等长文本列；
//  2. Go 端按长度窗 + 编辑距离取前 N；
//  3. 只为这 N 条回读完整明细。
func similarCandidates(r *http.Request, side, similar string, limit int) ([]candidateRow, error) {
	nq := normProduct(similar)
	out := []candidateRow{}
	if nq == "" {
		return out, nil
	}
	la := len([]rune(nq))
	// 浮点边界两侧各放宽 1 个字符，确保不会因为取整把合法候选剪掉；
	// 真正的阈值判断仍由下面的 similarity 完成。
	lo := int(float64(la)*0.55) - 1
	hi := int(float64(la)/0.55) + 1
	if lo < 0 {
		lo = 0
	}

	grouped, err := candidateGroupedSet(r)
	if err != nil {
		return nil, err
	}
	// 买卖侧过滤仍下推到 SQL：它只依赖本行字段，不产生跨表探测。
	sideWhere := candidateSideSQL(side)
	// product_norm 为空的历史行不做长度剪枝（归一化后的长度无法从原始名推断），
	// 直接放行交给 Go 端判定，避免旧数据被静默漏掉。
	// #nosec G201 -- 只有固定片段拼进 SQL，值全部走绑定参数。
	sqlStr := `SELECT id, COALESCE(product_norm,''), COALESCE(product,'') FROM items
        WHERE shop_id=? AND COALESCE(discarded_at,'')=''` + sideWhere +
		` AND (COALESCE(product_norm,'')='' OR (length(product_norm) BETWEEN ? AND ?))` +
		candidateOrderBy

	rows, err := db.Query(sqlStr, shopID(r), lo, hi)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	top := newCandidateTopN(limit)
	seq := 0
	for rows.Next() {
		var id int64
		var norm, product string
		if e := rows.Scan(&id, &norm, &product); e != nil {
			continue
		}
		if grouped[id] {
			continue
		}
		// 历史行 product_norm 为空时用原始名现算，与 itemProductNorm 一致。
		np := norm
		if np == "" {
			np = normProduct(product)
		}
		score := 0.0
		reason := ""
		if np == nq {
			// nq 非空（上面已判空），同名直接满分。
			score = 100
			reason = "同名"
		} else {
			score = similarity(nq, np) * 100
			if score < 55 {
				continue
			}
			reason = "相似推荐"
		}
		// Item 的其它字段留空，回读详情时再补齐；排序只看 Score 和 seq。
		top.push(candidateRow{Item: Item{ID: id}, Score: round2(score), Reason: reason}, seq)
		seq++
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()

	ranked := top.result()
	ids := make([]int64, len(ranked))
	for i, c := range ranked {
		ids[i] = c.Item.ID
	}
	hydrated, err := hydrateCandidates(ids)
	if err != nil {
		return nil, err
	}
	byID := make(map[int64]Item, len(hydrated))
	for _, it := range hydrated {
		byID[it.ID] = it
	}
	final := make([]candidateRow, 0, len(ranked))
	for _, c := range ranked {
		if it, ok := byID[c.Item.ID]; ok {
			c.Item = it
			final = append(final, c)
		}
	}
	return final, nil
}

var _ = sql.ErrNoRows

// /api/groups/by-item/{id}：返回包含该记录的所有联单（联动显示用）
func handleGroupsByItem(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(strings.TrimPrefix(r.URL.Path, "/api/groups/by-item/"), 10, 64)
	if err != nil {
		writeError(w, 400, "无效 id")
		return
	}
	rows, err := db.Query(`SELECT g.id,g.title,g.note,g.settled_at,g.created_at,g.updated_at
        FROM link_groups g JOIN group_items gi ON gi.group_id=g.id
        WHERE gi.item_id=? AND g.shop_id=? ORDER BY g.id DESC`, id, shopID(r))
	if err != nil {
		writeError(w, 500, "查询失败")
		return
	}
	out := []LinkGroup{}
	for rows.Next() {
		var g LinkGroup
		if rows.Scan(&g.ID, &g.Title, &g.Note, &g.SettledAt, &g.CreatedAt, &g.UpdatedAt) == nil {
			out = append(out, g)
		}
	}
	rows.Close() // 先关闭外层查询，避免单连接池嵌套查询死锁
	for i := range out {
		_, ids, _ := loadGroupItems(out[i].ID, shopID(r))
		out[i].ItemIDs = ids
	}
	writeJSON(w, map[string]interface{}{"items": out})
}

// /api/groups/{id}/settle：完结 / 重开联单。
// 完结只锁定联单对账；全局在库成本始终按卖单实际带走的成本冲减。
// 入参 {settled:bool}：显式传值时幂等地设为该状态；完全不传字段才按当前状态取反。
// 用 *bool 而不是 bool 才能区分「没传」和「明确传了 false」——否则对未完结联单
// 重复提交 {settled:false} 会被当成「切换」，反而把它完结掉。
func handleGroupSettle(w http.ResponseWriter, r *http.Request, id int64) {
	if r.Method != "POST" {
		writeError(w, 405, "method not allowed")
		return
	}
	var in struct {
		Settled *bool `json:"settled"`
	}
	if !decodeOptionalJSONBody(w, r, &in, maxTinyJSONBody) {
		return
	}
	var cur string
	if err := db.QueryRow("SELECT settled_at FROM link_groups WHERE id=? AND shop_id=?", id, shopID(r)).Scan(&cur); err != nil {
		writeError(w, 404, "联单不存在")
		return
	}
	currentlySettled := cur != ""
	newSettled := false
	if in.Settled != nil {
		// 显式意图：按请求设置，重复提交同一状态不会改变结果。
		newSettled = *in.Settled
	} else {
		// 未传字段（兼容旧调用）：按当前状态取反。
		newSettled = !currentlySettled
	}
	// 幂等：目标状态与当前一致时不刷新 settled_at，
	// 否则重复点「完结」会把完结时间一再改写，月结快照的时点就漂了。
	if newSettled == currentlySettled {
		writeJSON(w, map[string]interface{}{"ok": true, "settled": newSettled, "settled_at": cur, "unchanged": true})
		return
	}
	val := ""
	if newSettled {
		val = nowStr()
	}
	if _, err := db.Exec("UPDATE link_groups SET settled_at=?, updated_at=? WHERE id=? AND shop_id=?",
		val, versionStr(), id, shopID(r)); err != nil {
		writeError(w, 500, "更新失败")
		return
	}
	writeJSON(w, map[string]interface{}{"ok": true, "settled": newSettled, "settled_at": val})
}

// ensureSaleGroup 为卖出单建立 / 复用联单，并把卖出单与其关联的买进单都挂进去。
// 修正点：若一个关联买进单已经属于某个联单，则把本次卖出单并入“该买进单所在的联单”，
// 而非另建新联单——避免同一个买单被拆进多个联单、成本被重复计入（用户反馈“联单重复”）。
// 多个候选联单（卖单原属 A、买单原属 B）会合并为同一个，删除多余的。
// autoGroupForStandalone 手动「两侧一起填」存成一条独立记录后，自动给它建一张联单，
// 标题取商品名。用户要求这一步不用再手动去联单页点一次。
// 标题重名时加序号，避免一堆同名联单分不清。
func autoGroupForStandalone(itemID int64, product string, sid int64) int64 {
	if itemID <= 0 {
		return 0
	}
	base := strings.TrimSpace(product)
	if base == "" {
		base = "未命名联单"
	}
	title := base
	for i := 2; i <= 99; i++ {
		var n int
		db.QueryRow("SELECT COUNT(*) FROM link_groups WHERE shop_id=? AND title=?", sid, title).Scan(&n)
		if n == 0 {
			break
		}
		title = fmt.Sprintf("%s (%d)", base, i)
	}
	ts := nowStr()
	tx, err := db.Begin()
	if err != nil {
		return 0
	}
	defer tx.Rollback()
	gid, err := createGroupTx(tx, sid, title, "", ts)
	if err != nil {
		return 0
	}
	if err := setGroupItemsTx(tx, gid, []int64{itemID}, sid); err != nil {
		return 0
	}
	if err := tx.Commit(); err != nil {
		return 0
	}
	return gid
}

// ensureSaleGroup 将卖单和关联买入单并入同一联单，存在候选联单时复用并合并。
func ensureSaleGroup(saleID int64, purchaseIDs []int64, title string, sid int64) (int64, error) {
	if saleID <= 0 || len(purchaseIDs) == 0 {
		return 0, nil
	}
	title = strings.TrimSpace(title)
	if title == "" {
		var p string
		if err := db.QueryRow("SELECT product FROM items WHERE id=? AND shop_id=?", saleID, sid).Scan(&p); err == nil {
			title = strings.TrimSpace(p)
		}
		if title == "" {
			title = "联动单"
		}
	}

	// 候选联单：包含本卖单，或包含任一关联买单
	candGroups, err := collectCandidateGroups(saleID, purchaseIDs, sid)
	if err != nil {
		return 0, err
	}

	var target int64
	if len(candGroups) > 0 {
		// 主联单优先选“包含关联买单”的那个（买本是锚点），否则取卖单所在的
		target = pickAnchorGroup(candGroups, purchaseIDs, sid)
		// 合并：收集所有候选联单成员 + 卖单 + 关联买单，去重后写入主联单
		all := append([]int64{saleID}, purchaseIDs...)
		for _, g := range candGroups {
			if ids, e := loadGroupItemIDs(g, sid); e == nil {
				all = append(all, ids...)
			} else {
				return 0, e
			}
		}
		all = uniqueIDs(all)
		tx, err := db.Begin()
		if err != nil {
			return 0, err
		}
		defer tx.Rollback()
		if err := mergeGroupsTx(tx, target, candGroups, all, sid, title); err != nil {
			return 0, err
		}
		if err := tx.Commit(); err != nil {
			return 0, err
		}
	} else {
		ts := nowStr()
		tx, err := db.Begin()
		if err != nil {
			return 0, err
		}
		defer tx.Rollback()
		target, err = createGroupTx(tx, sid, title, "", ts)
		if err != nil {
			return 0, err
		}
		ids := uniqueIDs(append([]int64{saleID}, purchaseIDs...))
		if err := setGroupItemsTx(tx, target, ids, sid); err != nil {
			return 0, err
		}
		if err := tx.Commit(); err != nil {
			return 0, err
		}
	}
	return target, nil
}

// collectCandidateGroups 返回包含给定卖单或任一关联买单的所有联单 id（去重、升序）
func collectCandidateGroups(saleID int64, purchaseIDs []int64, shopID int64) ([]int64, error) {
	set := map[int64]bool{}
	for _, id := range append([]int64{saleID}, purchaseIDs...) {
		rows, err := db.Query(`SELECT gi.group_id FROM group_items gi
            JOIN link_groups g ON g.id=gi.group_id WHERE gi.item_id=? AND g.shop_id=?`, id, shopID)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var gid int64
			if rows.Scan(&gid) == nil {
				set[gid] = true
			}
		}
		rows.Close()
	}
	out := []int64{}
	for gid := range set {
		out = append(out, gid)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out, nil
}

// pickAnchorGroup 在候选联单中优先选“包含关联买单”的那个作为主联单，否则取第一个
func pickAnchorGroup(candGroups []int64, purchaseIDs []int64, shopID int64) int64 {
	pSet := map[int64]bool{}
	for _, p := range purchaseIDs {
		pSet[p] = true
	}
	for _, g := range candGroups {
		if ids, err := loadGroupItemIDs(g, shopID); err == nil {
			for _, id := range ids {
				if pSet[id] {
					return g
				}
			}
		}
	}
	return candGroups[0]
}

// loadGroupItemIDs 返回联单内的记录 id 列表
func loadGroupItemIDs(groupID int64, shopID int64) ([]int64, error) {
	rows, err := db.Query(`SELECT gi.item_id FROM group_items gi
        JOIN items i ON i.id=gi.item_id WHERE gi.group_id=? AND i.shop_id=?`, groupID, shopID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := []int64{}
	for rows.Next() {
		var id int64
		if rows.Scan(&id) == nil {
			ids = append(ids, id)
		}
	}
	return ids, nil
}

// /api/groups/link-sale：卖出单保存后建立 / 更新与多个买进单的联动。
// 只选中 1 个买进单时仍沿用 parent_id 成本分摊（在前端处理），这里负责 N:M 分组。
func handleLinkSale(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		writeError(w, 405, "method not allowed")
		return
	}
	var in struct {
		SaleID      int64   `json:"sale_id"`
		PurchaseIDs []int64 `json:"purchase_ids"`
		Title       string  `json:"title"`
	}
	if !decodeJSONBody(w, r, &in, maxNormalJSONBody) {
		return
	}
	if in.SaleID <= 0 || len(in.PurchaseIDs) == 0 {
		writeJSON(w, map[string]interface{}{"ok": true, "skipped": true})
		return
	}
	gid, err := ensureSaleGroup(in.SaleID, in.PurchaseIDs, in.Title, shopID(r))
	if err != nil {
		writeServerError(w, "关联", err)
		return
	}
	mergeAfterMutation(shopID(r))
	writeJSON(w, map[string]interface{}{"ok": true, "group_id": gid})
}

// mergeAfterMutation 在联单发生变更后自动合并“共享同一条记录”的重复联单，
// 使“合并联单”全自动化：后续买卖单一旦关联到某联单，就会自动并入，无需手动点按钮。
func mergeAfterMutation(shopID int64) {
	if _, err := autoMergeDuplicateGroups(shopID); err != nil {
		// 自动合并是“尽力而为”的安全网，失败不影响主流程
	}
}

// POST /api/groups/auto-merge：把“共享同一条记录（尤其是同一买单）”的多个联单
// 自动合并为一个，消除“同一买单被拆进多个联单、成本重复计入”的重复联单。
func handleAutoMerge(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		writeError(w, 405, "method not allowed")
		return
	}
	merged, err := autoMergeDuplicateGroups(shopID(r))
	if err != nil {
		writeServerError(w, "合并", err)
		return
	}
	writeJSON(w, map[string]interface{}{"ok": true, "merged_groups": merged})
}

// autoMergeDuplicateGroups 用并查集找出“共享同一条记录”的联单集合，合并为同一联单。
// 主联单取集合中最小的 id，其余联单删除（成员并入主联单）。
func autoMergeDuplicateGroups(sid int64) (int, error) {
	// 只处理本店联单：跨店并把两家的联单合在一起，会让成本重复计入且无法拆回。
	rows, err := db.Query(`SELECT gi.group_id, gi.item_id FROM group_items gi
        JOIN link_groups g ON g.id=gi.group_id WHERE g.shop_id=?`, sid)
	if err != nil {
		return 0, err
	}
	type pair struct{ g, it int64 }
	var pairs []pair
	for rows.Next() {
		var g, it int64
		if rows.Scan(&g, &it) == nil {
			pairs = append(pairs, pair{g, it})
		}
	}
	rows.Close()

	parent := map[int64]int64{}
	var find func(int64) int64
	find = func(x int64) int64 {
		if p, ok := parent[x]; !ok || p == x {
			parent[x] = x
			return x
		}
		parent[x] = find(parent[x])
		return parent[x]
	}
	union := func(a, b int64) {
		ra, rb := find(a), find(b)
		if ra != rb {
			parent[ra] = rb
		}
	}
	// 确保每个出现的联单都是并查集节点
	for _, p := range pairs {
		find(p.g)
	}
	// 同一记录所属的多个联单合并
	itemGroups := map[int64][]int64{}
	for _, p := range pairs {
		itemGroups[p.it] = append(itemGroups[p.it], p.g)
	}
	for _, gs := range itemGroups {
		for i := 1; i < len(gs); i++ {
			union(gs[0], gs[i])
		}
	}
	// 按根分组
	comp := map[int64][]int64{}
	for g := range parent {
		root := find(g)
		comp[root] = append(comp[root], g)
	}
	merged := 0
	for _, members := range comp {
		if len(members) <= 1 {
			continue
		}
		target := members[0]
		for _, m := range members {
			if m < target {
				target = m
			}
		}
		all := []int64{}
		for _, m := range members {
			if ids, e := loadGroupItemIDs(m, sid); e == nil {
				all = append(all, ids...)
			} else {
				return merged, e
			}
		}
		all = uniqueIDs(all)
		tx, err := db.Begin()
		if err != nil {
			return merged, err
		}
		if err := mergeGroupsTx(tx, target, members, all, sid, ""); err != nil {
			tx.Rollback()
			return merged, err
		}
		if err := tx.Commit(); err != nil {
			return merged, err
		}
		for _, m := range members {
			if m != target {
				merged++
			}
		}
	}
	return merged, nil
}

// sqlArgsIn 构造 `prefix IN (?,?,...)` 子句及其参数（SQLite 占位符）
func sqlArgsIn(prefix string, ids []interface{}) (string, []interface{}) {
	ph := make([]string, len(ids))
	for i := range ids {
		ph[i] = "?"
	}
	return prefix + " IN (" + strings.Join(ph, ",") + ")", ids
}

// settledGroupOf 返回该记录所属「已完结」联单的 id 与标题；0 表示未完结或不在联单里。
// 完结单是已经对过账的快照，直接改里面的单据会让联单统计和账面脱节，
// 所以编辑/删除前必须先回到「联单」页把联单重新开启。
func settledGroupOf(itemID, shopID int64) (int64, string) {
	var id int64
	var title string
	err := db.QueryRow(`SELECT g.id, g.title FROM group_items gi
        JOIN link_groups g ON g.id=gi.group_id
        WHERE gi.item_id=? AND g.shop_id=? AND g.settled_at<>'' LIMIT 1`,
		itemID, shopID).Scan(&id, &title)
	if err != nil {
		return 0, ""
	}
	return id, title
}

// settledBlockMsg 拼出统一的中文提示。
func settledBlockMsg(title, action string) string {
	if title == "" {
		title = "未命名联单"
	}
	return "「" + title + "」是已完结联单，" + action + "前请先在「联单」页把它重新开启"
}

// hydrateGroups 批量补全联单：两条 SQL 取全部成员明细和外部成交，再在内存里按联单分组。
// 之前每个联单各查两次（明细 + 外部成交），一千个联单就是两千次往返、三秒多；
// 这里改成常数次查询，排序规则与单联单查询完全一致。
func hydrateGroups(groups []LinkGroup, shopID int64) {
	if len(groups) == 0 {
		return
	}
	// 成员关系：明细 id -> 所属联单（正常一对一，但按多归属处理更稳）
	members := map[int64][]int64{}
	if rows, err := db.Query(`SELECT gi.group_id, gi.item_id FROM group_items gi
        JOIN link_groups g ON g.id=gi.group_id WHERE g.shop_id=?`, shopID); err == nil {
		for rows.Next() {
			var gid, iid int64
			if rows.Scan(&gid, &iid) == nil {
				members[iid] = append(members[iid], gid)
			}
		}
		rows.Close()
	}

	byGroup := make(map[int64][]Item, len(groups))
	rows, err := db.Query(`SELECT `+itemCols+` FROM items
        WHERE shop_id=? AND id IN (SELECT gi.item_id FROM group_items gi
            JOIN link_groups g ON g.id=gi.group_id WHERE g.shop_id=?)
        ORDER BY COALESCE(NULLIF(sell_time,''), NULLIF(buy_time,''), '') DESC, id DESC`, shopID, shopID)
	if err == nil {
		for rows.Next() {
			it, scanErr := scanItem(rows)
			if scanErr != nil {
				continue
			}
			for _, gid := range members[it.ID] {
				byGroup[gid] = append(byGroup[gid], it)
			}
		}
		rows.Close()
	}

	exts := map[int64][]GroupExternal{}
	if rows, err := db.Query(`SELECT group_id, id, kind, product, amount, quantity, counterparty, deal_time, note, source
        FROM group_externals WHERE shop_id=? ORDER BY deal_time, id`, shopID); err == nil {
		for rows.Next() {
			var gid int64
			var e GroupExternal
			if rows.Scan(&gid, &e.ID, &e.Kind, &e.Product, &e.Amount, &e.Quantity,
				&e.Counterparty, &e.Time, &e.Note, &e.Source) == nil {
				exts[gid] = append(exts[gid], e)
			}
		}
		rows.Close()
	}

	for i := range groups {
		g := &groups[i]
		// 保持与单联单查询一致的空值形态：JSON 里是 []，不是 null
		if items, ok := byGroup[g.ID]; ok {
			g.Items = items
		} else {
			g.Items = []Item{}
		}
		ids := make([]int64, 0, len(g.Items))
		for _, it := range g.Items {
			ids = append(ids, it.ID)
		}
		g.ItemIDs = ids
		if e, ok := exts[g.ID]; ok {
			g.Externals = e
		} else {
			g.Externals = []GroupExternal{}
		}
		g.Stats = computeGroupStats(g.Items, g.Externals)
	}
}
