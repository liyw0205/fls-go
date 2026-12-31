package onlinescripts

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"fls-go/internal/jobs"
	"fls-go/internal/operations"
	"fls-go/internal/store"
)

// publishIndex 通过真实 Job 流水线刷新一次目录，返回服务与目录快照。
func publishIndex(t *testing.T, payload string) (*Service, *store.Store, Catalog) {
	t.Helper()
	ctx := context.Background()
	database, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(payload)) }))
	t.Cleanup(server.Close)
	client := server.Client()
	client.Timeout = 2 * time.Second
	service, err := New(database, client)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.EnsureDefault(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := database.DB.ExecContext(ctx, "UPDATE online_sources SET url=? WHERE id=?", server.URL, defaultSourceID); err != nil {
		t.Fatal(err)
	}
	queue, err := jobs.New(database, operations.New(database), jobs.Options{Workers: 1, Queue: 2})
	if err != nil {
		t.Fatal(err)
	}
	if err := queue.Register(RefreshKind, service.Handler); err != nil {
		t.Fatal(err)
	}
	if err := queue.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	if err := queue.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		stopCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = queue.Stop(stopCtx)
		_ = service.Close()
	})
	request := operations.Request{Principal: "admin", RequestID: strings.Repeat("7", 32), Key: strings.Repeat("8", 32)}
	submission, err := service.Submit(ctx, queue, request)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		job, err := queue.Get(ctx, "admin", submission.Job.ID)
		if err != nil {
			t.Fatal(err)
		}
		switch job.Status {
		case "queued", "running", "prepared", "pending":
			time.Sleep(10 * time.Millisecond)
			continue
		case "succeeded":
			catalog, err := service.List(ctx, 1, 20, "", "")
			if err != nil {
				t.Fatal(err)
			}
			return service, database, catalog
		default:
			t.Fatalf("refresh job did not succeed: %+v", job)
		}
	}
	t.Fatal("refresh job did not finish")
	return nil, nil, Catalog{}
}

const categoryIndex = `[
 {"id":"checkin","name":"每日签到","type":"raw","category":"签到","link":"https://example.test/checkin.py","link_name":"checkin.py"},
 {"id":"cloud","name":"网盘转存","type":"raw","category":" 网盘 ","link":"https://example.test/cloud.py","link_name":"cloud.py"},
 {"id":"tools","name":"Small tools","type":"raw","category":"Tools","link":"https://example.test/tools.py","link_name":"tools.py"},
 {"id":"legacy","name":"无分类脚本","type":"raw","link":"https://example.test/legacy.py","link_name":"legacy.py"}
]`

func TestCatalogPublishesAndFiltersCategories(t *testing.T) {
	ctx := context.Background()
	service, _, catalog := publishIndex(t, categoryIndex)
	if len(catalog.Items) != 4 {
		t.Fatalf("unexpected catalog size: %+v", catalog.Items)
	}
	byID := map[string]Script{}
	for _, item := range catalog.Items {
		byID[item.ID] = item
	}
	// 「 网盘 」入库时裁掉两侧空白；没有分类的脚本输出空字符串而不是省略字段。
	if byID["checkin"].Category != "签到" || byID["cloud"].Category != "网盘" || byID["tools"].Category != "Tools" || byID["legacy"].Category != "" {
		t.Fatalf("categories not published as expected: %+v", catalog.Items)
	}
	want := []ScriptCategory{{Name: "Tools", Count: 1}, {Name: "签到", Count: 1}, {Name: "网盘", Count: 1}, {Name: "", Count: 1}}
	if got, _ := json.Marshal(catalog.Categories); string(got) == "" || len(catalog.Categories) != len(want) {
		t.Fatalf("unexpected category aggregation: %+v", catalog.Categories)
	}
	for i, expect := range want {
		if catalog.Categories[i] != expect {
			t.Fatalf("category slot %d = %+v, want %+v", i, catalog.Categories[i], expect)
		}
	}

	// 搜索词现在也能命中分类名，且分类计数跟随搜索收窄。
	found, err := service.List(ctx, 1, 20, "网盘", "")
	if err != nil || found.Total != 1 || found.Items[0].ID != "cloud" {
		t.Fatalf("search by category failed: %+v, %v", found, err)
	}
	if len(found.Categories) != 1 || found.Categories[0].Name != "网盘" || found.Categories[0].Count != 1 {
		t.Fatalf("category counts did not follow the search term: %+v", found.Categories)
	}

	// 分类是精确匹配而不是前缀匹配，并且计数不受当前选中分类影响（chip 不会被点没）。
	exact, err := service.List(ctx, 1, 20, "", "网盘")
	if err != nil || exact.Total != 1 || exact.Items[0].ID != "cloud" {
		t.Fatalf("category filter failed: %+v, %v", exact.Items, err)
	}
	if len(exact.Categories) != 4 {
		t.Fatalf("category counts must ignore the selected category: %+v", exact.Categories)
	}
	if prefix, err := service.List(ctx, 1, 20, "", "网"); err != nil || prefix.Total != 0 {
		t.Fatalf("category prefix match leaked results: %+v, %v", prefix.Items, err)
	}
	if folded, err := service.List(ctx, 1, 20, "", "tools"); err != nil || folded.Total != 1 || folded.Items[0].ID != "tools" {
		t.Fatalf("category match is not case-insensitive: %+v, %v", folded.Items, err)
	}

	// 「未分类」与 none 都指向源里没有给分类的脚本。
	for _, token := range []string{"未分类", "none"} {
		none, err := service.List(ctx, 1, 20, "", token)
		if err != nil || none.Total != 1 || none.Items[0].ID != "legacy" {
			t.Fatalf("uncategorized filter %q failed: %+v, %v", token, none.Items, err)
		}
	}

	// 搜索与分类可叠加，矛盾组合返回空而不是猜。
	if both, err := service.List(ctx, 1, 20, "签到", "网盘"); err != nil || both.Total != 0 {
		t.Fatalf("conflicting filters returned items: %+v, %v", both.Items, err)
	}
	// 非法分类值按参数错误处理，规则与 q 一致。
	if _, err := service.List(ctx, 1, 20, "", "分类\n换行"); err != ErrInvalid {
		t.Fatalf("control character category accepted: %v", err)
	}
	if _, err := service.List(ctx, 1, 20, "", strings.Repeat("分", 120)); err != ErrInvalid {
		t.Fatalf("oversized category accepted: %v", err)
	}
}

func TestCategoryNormalizationDegradesInsteadOfRejectingIndex(t *testing.T) {
	long := strings.Repeat("分类", 30) // 60 个字符，超过 40 上限
	items, err := decodeIndex([]byte(`[
	 {"id":"a","name":"A","type":"raw","category":"  签到  ","link":"https://example.test/a.py"},
	 {"id":"b","name":"B","type":"raw","category":"` + long + `","link":"https://example.test/b.py"},
	 {"id":"c","name":"C","type":"raw","category":"带\t制表符","link":"https://example.test/c.py"}
	]`))
	if err != nil {
		t.Fatalf("dirty category rejected the whole index: %v", err)
	}
	if len(items) != 3 {
		t.Fatalf("unexpected item count: %d", len(items))
	}
	if items[0].Category != "签到" {
		t.Fatalf("category was not trimmed: %q", items[0].Category)
	}
	if items[1].Category != "" || items[2].Category != "" {
		t.Fatalf("oversized or control-character category was not dropped: %q %q", items[1].Category, items[2].Category)
	}
	// 归一化必须可重复：写进缓存后再读回来仍然通过同一份校验。
	for _, item := range items {
		if !validSourceItem(item) {
			t.Fatalf("normalized item rejected on reload: %+v", item)
		}
	}
	// 类型不对（非字符串）属于源数据格式损坏，仍然拒绝。
	if _, err := decodeIndex([]byte(`[{"id":"d","name":"D","type":"raw","category":123,"link":"https://example.test/d.py"}]`)); err != ErrInvalid {
		t.Fatalf("non-string category accepted: %v", err)
	}
}

// 升级前发布的缓存没有 category 字段，升级后必须照常可读，快照版本哈希也仍然算得通。
func TestLegacyCatalogWithoutCategoryStillReadsAndVerifies(t *testing.T) {
	ctx := context.Background()
	database, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	service, err := New(database, &http.Client{Timeout: 2 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()
	if err := service.EnsureDefault(ctx); err != nil {
		t.Fatal(err)
	}
	metadata := `{"id":"old","name":"Old script","type":"raw","link":"https://example.test/old.py","link_name":"old.py","install":"","doc_link":"","task_link":""}`
	tasksJSON := `[]`
	hash := sha256.Sum256([]byte(metadata + tasksJSON))
	version := hex.EncodeToString(hash[:])
	cache := `{"items":[` + metadata + `]}`
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := database.DB.ExecContext(ctx, "UPDATE online_sources SET version=?,cache_json=?,sync_result_json=? WHERE id=?",
		version, cache, `{"status":"succeeded","message":"Catalog refreshed"}`, defaultSourceID); err != nil {
		t.Fatal(err)
	}
	if _, err := database.DB.ExecContext(ctx, `INSERT INTO online_scripts(id,source_id,version,cache_json,tasks_json,sync_result_json,last_synced_at,created_at,updated_at) VALUES('old','default',?,?,?,'{}',?,?,?)`,
		version, metadata, tasksJSON, now, now, now); err != nil {
		t.Fatal(err)
	}
	catalog, err := service.List(ctx, 1, 20, "", "")
	if err != nil || catalog.Total != 1 || catalog.Items[0].Category != "" {
		t.Fatalf("legacy catalog is not readable: %+v, %v", catalog, err)
	}
	if len(catalog.Categories) != 1 || catalog.Categories[0].Name != "" || catalog.Categories[0].Count != 1 {
		t.Fatalf("legacy catalog did not aggregate into the uncategorized bucket: %+v", catalog.Categories)
	}
	if none, err := service.List(ctx, 1, 20, "", "未分类"); err != nil || none.Total != 1 {
		t.Fatalf("legacy catalog unreachable through the uncategorized filter: %+v, %v", none.Items, err)
	}
	public, _ := json.Marshal(catalog.Items[0])
	if !strings.Contains(string(public), `"category":""`) {
		t.Fatalf("category is not always emitted: %s", public)
	}
	// 安装/导入快照要用的行仍按原字节校验通过（旧 metadata 不含 category 键）。
	var storedVersion, storedMetadata, storedTasks string
	if err := database.DB.QueryRowContext(ctx, "SELECT version,cache_json,tasks_json FROM online_scripts WHERE id='old'").Scan(&storedVersion, &storedMetadata, &storedTasks); err != nil {
		t.Fatal(err)
	}
	check := sha256.Sum256([]byte(storedMetadata + storedTasks))
	if got := hex.EncodeToString(check[:]); got != storedVersion {
		t.Fatalf("legacy script snapshot no longer verifies: %s != %s", got, storedVersion)
	}
	var replay sourceItem
	if err := json.Unmarshal([]byte(storedMetadata), &replay); err != nil || replay.Category != "" || !validSourceItem(replay) {
		t.Fatalf("legacy metadata rejected on reload: %+v, %v", replay, err)
	}
}
