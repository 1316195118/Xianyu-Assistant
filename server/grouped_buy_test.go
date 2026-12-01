package main

import "testing"

// loadGroupedWithBuy 的语义：只要所在联单里有「未售出的买进单」，联单内所有成员
// 都算「已由联单核算成本」。这条查询以前是逐行 EXISTS（2000 条单据要 3 秒），
// 改成 JOIN 后必须保持结果完全一致——这里用最小数据集把边界钉住。
func TestLoadGroupedWithBuy(t *testing.T) {
	newExtrasEnv(t)

	// 联单 A：买进 + 卖出（均应命中）
	buyID, err := insertItem(&Item{Product: "A-买进", BuyPrice: 100, BuyTime: "2026-11-01 10:00:00"}, 1, nowStr())
	if err != nil {
		t.Fatal(err)
	}
	sellID, err := insertItem(&Item{Product: "A-卖出", SellPrice: 150, SellTime: "2026-11-02 10:00:00"}, 1, nowStr())
	if err != nil {
		t.Fatal(err)
	}
	resA, _ := db.Exec(`INSERT INTO link_groups(shop_id,title,note,created_at,updated_at) VALUES(1,'A','',?,?)`, nowStr(), nowStr())
	gidA, _ := resA.LastInsertId()
	if _, err := db.Exec(`INSERT INTO group_items(group_id,item_id) VALUES(?,?),(?,?)`, gidA, buyID, gidA, sellID); err != nil {
		t.Fatal(err)
	}

	// 联单 B：只有卖出（不应命中）
	sell2, err := insertItem(&Item{Product: "B-卖出", SellPrice: 80, SellTime: "2026-11-03 10:00:00"}, 1, nowStr())
	if err != nil {
		t.Fatal(err)
	}
	resB, _ := db.Exec(`INSERT INTO link_groups(shop_id,title,note,created_at,updated_at) VALUES(1,'B','',?,?)`, nowStr(), nowStr())
	gidB, _ := resB.LastInsertId()
	if _, err := db.Exec(`INSERT INTO group_items(group_id,item_id) VALUES(?,?)`, gidB, sell2); err != nil {
		t.Fatal(err)
	}

	got := loadGroupedWithBuy(1)
	if !got[buyID] || !got[sellID] {
		t.Fatalf("联单 A 的成员应全部命中，实际 %v", got)
	}
	if got[sell2] {
		t.Fatalf("联单 B 没有买进单，不应命中")
	}

	// 跨店隔离：别家店铺的联单不能影响本店结果
	resC, _ := db.Exec(`INSERT INTO link_groups(shop_id,title,note,created_at,updated_at) VALUES(2,'C','',?,?)`, nowStr(), nowStr())
	gidC, _ := resC.LastInsertId()
	otherBuy, err := insertItem(&Item{Product: "C-买进", BuyPrice: 50, BuyTime: "2026-11-04 10:00:00"}, 2, nowStr())
	if err != nil {
		t.Fatal(err)
	}
	otherSell, err := insertItem(&Item{Product: "C-卖出", SellPrice: 70, SellTime: "2026-11-05 10:00:00"}, 2, nowStr())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO group_items(group_id,item_id) VALUES(?,?),(?,?)`, gidC, otherBuy, gidC, otherSell); err != nil {
		t.Fatal(err)
	}
	got = loadGroupedWithBuy(1)
	if got[otherSell] {
		t.Fatalf("别家店铺的联单不应进入本店结果")
	}
}
