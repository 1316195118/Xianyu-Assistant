package main

import (
	"encoding/json"
	"fmt"
	"os"
	"testing"
)

// TestHydrateGroupsMatchesPerGroup 批量补全与逐单补全必须产出完全一样的结构：
// 明细顺序、ItemIDs、外部成交、统计数字都不能有差别。
func TestHydrateGroupsMatchesPerGroup(t *testing.T) {
	os.Setenv("DB_PATH", t.TempDir()+"/hydrate.db")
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

	ts := nowStr()
	var ids []int64
	for g := 0; g < 3; g++ {
		res, err := db.Exec(`INSERT INTO link_groups (shop_id,title,note,created_at,updated_at) VALUES (1,?,'',?,?)`,
			fmt.Sprintf("联单%d", g), ts, ts)
		if err != nil {
			t.Fatalf("建联单: %v", err)
		}
		gid, _ := res.LastInsertId()
		ids = append(ids, gid)

		// 每条联单：1 个买进 + 2 个卖出（成交时间不同，验证排序）
		pid, err := insertItem(&Item{
			Product: fmt.Sprintf("货%d", g), Quantity: 2,
			BuyPrice: 100, BuyShipping: 8, BuyTime: "2026-03-01 09:00:00",
		}, defaultShopID, ts)
		if err != nil {
			t.Fatalf("插入买进单: %v", err)
		}
		db.Exec(`INSERT INTO group_items (group_id,item_id) VALUES (?,?)`, gid, pid)
		for s := 0; s < 2; s++ {
			sid, err := insertItem(&Item{
				Product: fmt.Sprintf("货%d", g), ParentID: pid, Quantity: 1,
				SellPrice: 90, SellNet: 89,
				SellTime: fmt.Sprintf("2026-04-0%d 12:00:00", s+1+s),
			}, defaultShopID, ts)
			if err != nil {
				t.Fatalf("插入卖出单: %v", err)
			}
			db.Exec(`INSERT INTO group_items (group_id,item_id) VALUES (?,?)`, gid, sid)
		}
		// 外部成交：一笔卖出、一笔买入
		if _, err := db.Exec(`INSERT INTO group_externals
            (group_id,shop_id,kind,product,amount,quantity,counterparty,deal_time,note,source,created_at,updated_at)
            VALUES (?,1,'sell','外部货',120,1,'买家A','2026-04-05 10:00:00','备注','自采',?,?)`, gid, ts, ts); err != nil {
			t.Fatalf("插入外部成交: %v", err)
		}
	}

	// 逐单补全（旧路径）
	oneByOne := make([]LinkGroup, 0, len(ids))
	for _, id := range ids {
		g := LinkGroup{ID: id}
		hydrateGroup(&g, defaultShopID)
		oneByOne = append(oneByOne, g)
	}
	// 批量补全（新路径）
	batch := make([]LinkGroup, 0, len(ids))
	for _, id := range ids {
		batch = append(batch, LinkGroup{ID: id})
	}
	hydrateGroups(batch, defaultShopID)

	// 只比较补全出来的字段，避免未初始化的零值字段干扰
	type view struct {
		Items     []Item          `json:"items"`
		ItemIDs   []int64         `json:"item_ids"`
		Externals []GroupExternal `json:"externals"`
		Stats     GroupStats      `json:"stats"`
	}
	pick := func(g LinkGroup) view {
		return view{Items: g.Items, ItemIDs: g.ItemIDs, Externals: g.Externals, Stats: g.Stats}
	}
	for i := range oneByOne {
		a, _ := json.Marshal(pick(oneByOne[i]))
		b, _ := json.Marshal(pick(batch[i]))
		if string(a) != string(b) {
			t.Fatalf("联单 %d 补全结果不一致\n逐单: %s\n批量: %s", oneByOne[i].ID, a, b)
		}
	}
}
