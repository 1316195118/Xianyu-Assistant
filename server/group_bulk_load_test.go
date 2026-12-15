package main

import (
	"database/sql"
	"testing"
)

// commitTx 提交事务（saveGroupExternalsTx 需要 Tx；不提交会把库锁住）。
func commitTx(t *testing.T, tx *sql.Tx) {
	t.Helper()
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit tx: %v", err)
	}
}

// mustBegin 开一个事务（saveGroupExternalsTx 需要 Tx）。
func mustBegin(t *testing.T) *sql.Tx {
	t.Helper()
	tx, err := db.Begin()
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	return tx
}

// setupOwnershipIsolationForBulkTest 造第二家店（shop 2）的联单，返回其组号。
// 用于验证「拿本店的 shop_id 去读别家联单号」时读不到任何数据。
func setupOwnershipIsolationForBulkTest(t *testing.T) int64 {
	t.Helper()
	ts := "2026-05-10 09:00:00"
	id, err := insertItem(&Item{Product: "别家店的货", BuyPrice: 100, Quantity: 1, BuyTime: ts}, 2, ts)
	if err != nil {
		t.Fatalf("insert other shop item: %v", err)
	}
	res, err := db.Exec("INSERT INTO link_groups(shop_id, title, created_at, updated_at) VALUES(?,?,?,?)",
		2, "别家联单", ts, ts)
	if err != nil {
		t.Fatalf("insert other shop group: %v", err)
	}
	gid, _ := res.LastInsertId()
	if _, err := db.Exec("INSERT INTO group_items(group_id, item_id) VALUES(?,?)", gid, id); err != nil {
		t.Fatalf("insert other shop group_items: %v", err)
	}
	return gid
}

// TestGroupBulkLoadersMatchSingle 锁定批量读取与逐个读取的结果等价。
//
// #16 把统计附加接口里「每个已完结联单各发两条查询」改成批量，
// 这一步只有在「批量读出来的成员、外部成交、金额」与原来逐个读**完全一致**时才安全。
// 该测试同时校验顺序：computeGroupStats 对顺序敏感（买进/卖单配对），
// 顺序错了利润就会变，所以逐条比对而不只是比集合。
func TestGroupBulkLoadersMatchSingle(t *testing.T) {
	newExtrasEnv(t)
	ts := "2026-05-10 09:00:00"

	// 造 3 张联单，成员数量与成交时间刻意打乱，覆盖同秒、同商品多批次等情况。
	type fixture struct {
		buyIDs  []int64
		saleIDs []int64
	}
	build := func(title string, buyPrices []float64, salePrices []float64, buyTime string) int64 {
		var f fixture
		for _, p := range buyPrices {
			id, err := insertItem(&Item{
				Product: title + "货", BuyPrice: p, Quantity: 1, BuyTime: buyTime,
			}, defaultShopID, ts)
			if err != nil {
				t.Fatalf("insert buy: %v", err)
			}
			f.buyIDs = append(f.buyIDs, id)
		}
		for i, p := range salePrices {
			parent := int64(0)
			if i < len(f.buyIDs) {
				parent = f.buyIDs[i]
			}
			id, err := insertItem(&Item{
				Product: title + "货", ParentID: parent,
				SellPrice: p, SellNet: p - 5, SellFee: 5, Quantity: 1,
				SellTime: buyTime[:11] + "1" + string(rune('0'+i)) + ":00:00",
			}, defaultShopID, ts)
			if err != nil {
				t.Fatalf("insert sale: %v", err)
			}
			f.saleIDs = append(f.saleIDs, id)
		}
		res, err := db.Exec("INSERT INTO link_groups(shop_id, title, created_at, updated_at) VALUES(?,?,?,?)",
			defaultShopID, title, ts, ts)
		if err != nil {
			t.Fatalf("insert group: %v", err)
		}
		gid, _ := res.LastInsertId()
		all := append(append([]int64{}, f.buyIDs...), f.saleIDs...)
		if err := setGroupItems(gid, all, defaultShopID); err != nil {
			t.Fatalf("setGroupItems: %v", err)
		}
		// 每张联单再加两条外部成交（一买一卖），覆盖 group_externals 分支
		buyTx := mustBegin(t)
		if err := saveGroupExternalsTx(buyTx, gid, defaultShopID, []GroupExternal{
			{Kind: "buy", Product: title + "外部买", Amount: 88, Quantity: 1, Time: "2026-05-11 10:00:00"},
			{Kind: "sell", Product: title + "外部卖", Amount: 128, Quantity: 1, Time: "2026-05-12 10:00:00"},
		}, "buy"); err != nil {
			t.Fatalf("saveGroupExternalsTx buy: %v", err)
		}
		commitTx(t, buyTx)
		sellTx := mustBegin(t)
		if err := saveGroupExternalsTx(sellTx, gid, defaultShopID, []GroupExternal{
			{Kind: "sell", Product: title + "外部卖", Amount: 156, Quantity: 1, Time: "2026-05-13 10:00:00"},
		}, "sell"); err != nil {
			t.Fatalf("saveGroupExternalsTx sell: %v", err)
		}
		commitTx(t, sellTx)
		return gid
	}

	g1 := build("甲联单", []float64{300, 200}, []float64{360, 240}, "2026-05-10 09:00:00")
	g2 := build("乙联单", []float64{500}, []float64{620}, "2026-05-10 09:00:00") // 与甲同秒
	g3 := build("丙联单", []float64{150, 120, 90}, []float64{200, 160, 130}, "2026-05-09 08:00:00")

	gids := []int64{g1, g2, g3}

	bulkItems, err := loadGroupItemsBulk(gids, defaultShopID)
	if err != nil {
		t.Fatalf("loadGroupItemsBulk: %v", err)
	}
	bulkExts, err := loadGroupExternalsBulk(gids, defaultShopID)
	if err != nil {
		t.Fatalf("loadGroupExternalsBulk: %v", err)
	}

	for _, gid := range gids {
		wantItems, _, err := loadGroupItems(gid, defaultShopID)
		if err != nil {
			t.Fatalf("loadGroupItems(%d): %v", gid, err)
		}
		gotItems := bulkItems[gid]
		if len(wantItems) != len(gotItems) {
			t.Fatalf("联单 %d 成员数不一致: want=%d got=%d", gid, len(wantItems), len(gotItems))
		}
		for i := range wantItems {
			if wantItems[i].ID != gotItems[i].ID {
				t.Errorf("联单 %d 第 %d 条顺序/成员不一致: want id=%d got id=%d",
					gid, i, wantItems[i].ID, gotItems[i].ID)
			}
			if wantItems[i].Kind != gotItems[i].Kind ||
				wantItems[i].SellPrice != gotItems[i].SellPrice ||
				wantItems[i].BuyPrice != gotItems[i].BuyPrice {
				t.Errorf("联单 %d 第 %d 条字段不一致:\n want=%+v\n  got=%+v",
					gid, i, wantItems[i], gotItems[i])
			}
		}

		wantExts := loadGroupExternals(gid, defaultShopID)
		gotExts := bulkExts[gid]
		if len(wantExts) != len(gotExts) {
			t.Fatalf("联单 %d 外部成交数不一致: want=%d got=%d", gid, len(wantExts), len(gotExts))
		}
		for i := range wantExts {
			if wantExts[i].ID != gotExts[i].ID || wantExts[i].Amount != gotExts[i].Amount ||
				wantExts[i].Time != gotExts[i].Time || wantExts[i].Kind != gotExts[i].Kind {
				t.Errorf("联单 %d 外部成交第 %d 条不一致:\n want=%+v\n  got=%+v",
					gid, i, wantExts[i], gotExts[i])
			}
		}

		// 最关键的一步：统计结果必须逐字段相等。
		wantStats := computeGroupStats(wantItems, wantExts)
		gotStats := computeGroupStats(gotItems, gotExts)
		if wantStats != gotStats {
			t.Errorf("联单 %d 统计不一致:\n want=%+v\n  got=%+v", gid, wantStats, gotStats)
		}
	}
}

// TestGroupBulkLoadersHandleEmptyAndMissing 边界：空输入、不存在的联单号。
func TestGroupBulkLoadersHandleEmptyAndMissing(t *testing.T) {
	newExtrasEnv(t)

	items, err := loadGroupItemsBulk(nil, defaultShopID)
	if err != nil {
		t.Fatalf("空输入不应报错: %v", err)
	}
	if len(items) != 0 {
		t.Fatalf("空输入应返回空映射，实际 %d 项", len(items))
	}
	exts, err := loadGroupExternalsBulk([]int64{}, defaultShopID)
	if err != nil {
		t.Fatalf("空输入不应报错: %v", err)
	}
	if len(exts) != 0 {
		t.Fatalf("空输入应返回空映射，实际 %d 项", len(exts))
	}

	// 不存在的联单号：不报错、不返回条目，也不能把别人的数据带出来。
	items, err = loadGroupItemsBulk([]int64{999991, 999992}, defaultShopID)
	if err != nil {
		t.Fatalf("不存在的联单不应报错: %v", err)
	}
	if len(items) != 0 {
		t.Fatalf("不存在的联单不应有成员，实际 %d 项", len(items))
	}

	// 跨店隔离：拿本店（shop 1）的 shop_id 去读别家（shop 2）的联单号，必须读不到。
	// group_items 没有 shop_id，只能靠 JOIN link_groups 校验，这里就是那条校验的守门测试。
	otherGID := setupOwnershipIsolationForBulkTest(t)
	items, err = loadGroupItemsBulk([]int64{otherGID}, defaultShopID)
	if err != nil {
		t.Fatalf("跨店读取不应报错: %v", err)
	}
	if len(items) != 0 {
		t.Fatalf("跨店读取泄露了别家联单成员: %d 项", len(items))
	}
	exts, err = loadGroupExternalsBulk([]int64{otherGID}, defaultShopID)
	if err != nil {
		t.Fatalf("跨店读取外部成交不应报错: %v", err)
	}
	if len(exts) != 0 {
		t.Fatalf("跨店读取泄露了别家外部成交: %d 项", len(exts))
	}
}
