package main

import (
	"encoding/json"
	"os"
	"testing"
)

// goldenStatsJSON 是重构前 handleStats 在固定数据集上的完整输出。
// 任何统计口径的变化都必须让它失效——这是「提炼纯计算」时的行为锚点。
const goldenStatsJSON = `{"total_count":4,"sold_count":3,"pending_count":0,"total_sales":290,"total_net":285,"total_cost":171,"total_profit":119,"total_price":290,"holding_cost":0,"released_cost":0,"total_shipping":10,"total_wuyou_fee":0,"total_fee":3,"total_goods":158,"total_invest":161,"stock_30":0,"stock_60":0,"stock_90":0,"stock_old":0,"profit_margin":41.03,"avg_profit":39.67,"settled_sales":88,"settled_cost":53,"settled_net":88,"settled_profit":35,"settled_sold":1,"discarded_count":1,"today_sales":0,"today_count":0,"week_sales":0,"month_sales":0}`

// seedGoldenStats 构造一份覆盖所有分支的固定账本：
// 买进单 + 联单分摊卖单 + 独立整单 + 弃单 + 寄卖 + 已完结联单。
func seedGoldenStats(t *testing.T) {
	t.Helper()
	ts := "2020-01-01 00:00:00"

	// 买进单 A：2 件，100 + 8 运费
	pid, err := insertItem(&Item{
		Product: "锚点货A", Quantity: 2, BuyPrice: 100, BuyShipping: 8,
		BuyTime: "2020-01-01 09:00:00", BuyOrderNo: "B-A",
	}, defaultShopID, ts)
	if err != nil {
		t.Fatalf("插入买进单: %v", err)
	}
	// 两张卖单挂在 A 上，都没填单件成本 → 走联单分摊
	s1, err := insertItem(&Item{
		Product: "锚点货A", ParentID: pid, Quantity: 1,
		SellPrice: 80, SellFee: 1, SellNet: 79, SellShipping: 5,
		SellTime: "2020-02-01 12:00:00", SellOrderNo: "S-1",
	}, defaultShopID, ts)
	if err != nil {
		t.Fatalf("插入卖单1: %v", err)
	}
	s2, err := insertItem(&Item{
		Product: "锚点货A", ParentID: pid, Quantity: 1,
		SellPrice: 120, SellFee: 2, SellNet: 118,
		SellTime: "2020-02-02 12:00:00", SellOrderNo: "S-2",
	}, defaultShopID, ts)
	if err != nil {
		t.Fatalf("插入卖单2: %v", err)
	}
	// 把买单和两张卖单挂进同一个联单，触发「按成交价占比分摊成本」
	res, err := db.Exec(`INSERT INTO link_groups (shop_id, title, created_at, updated_at) VALUES (1,'锚点联单',?,?)`, ts, ts)
	if err != nil {
		t.Fatalf("插入联单: %v", err)
	}
	gid, _ := res.LastInsertId()
	for _, iid := range []int64{pid, s1, s2} {
		if _, err := db.Exec(`INSERT INTO group_items (group_id, item_id) VALUES (?,?)`, gid, iid); err != nil {
			t.Fatalf("插入联单成员: %v", err)
		}
	}
	// 独立整单：两侧都填
	if _, err := insertItem(&Item{
		Product: "锚点整单", Quantity: 1,
		BuyPrice: 50, BuyShipping: 3, SellPrice: 90, SellNet: 88, SellShipping: 2,
		BuyTime: "2020-01-05 09:00:00", SellTime: "2020-02-05 12:00:00",
	}, defaultShopID, ts); err != nil {
		t.Fatalf("插入整单: %v", err)
	}
	// 弃单：金额再大也不进任何合计
	did, err := insertItem(&Item{
		Product: "锚点弃单", Quantity: 1,
		BuyPrice: 999, SellPrice: 1234, SellNet: 1234,
		BuyTime: "2020-01-06 09:00:00", SellTime: "2020-02-06 12:00:00",
	}, defaultShopID, ts)
	if err != nil {
		t.Fatalf("插入弃单: %v", err)
	}
	if _, err := db.Exec("UPDATE items SET discarded_at=? WHERE id=?", ts, did); err != nil {
		t.Fatalf("标记弃单: %v", err)
	}
	// 寄卖：货是别人的
	if _, err := insertItem(&Item{
		Product: "锚点寄卖", Quantity: 1, Source: "寄卖",
		BuyPrice: 200, SellPrice: 300, SellNet: 300,
		BuyTime: "2020-01-07 09:00:00", SellTime: "2020-02-07 12:00:00",
	}, defaultShopID, ts); err != nil {
		t.Fatalf("插入寄卖: %v", err)
	}
}

// TestStatsGolden 锁定统计结果：重构前后必须完全一致。
func TestStatsGolden(t *testing.T) {
	os.Setenv("DB_PATH", t.TempDir()+"/golden.db")
	defer os.Unsetenv("DB_PATH")
	if err := initDB(); err != nil {
		t.Fatalf("initDB: %v", err)
	}
	defer func() {
		if db != nil {
			db.Close()
			db = nil
		}
	}()

	seedGoldenStats(t)
	s := callStats(t)
	raw, err := json.Marshal(s)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if goldenStatsJSON == "PLACEHOLDER" {
		t.Fatalf("请把下面的输出写进 goldenStatsJSON：\n%s", raw)
	}
	if string(raw) != goldenStatsJSON {
		t.Fatalf("统计结果与基线不一致\n got: %s\nwant: %s", raw, goldenStatsJSON)
	}
}
