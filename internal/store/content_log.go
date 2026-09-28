package store

import (
	"strings"

	"gorm.io/gorm"
)

// contentLogCols content_log 的列顺序，与 ContentLog 的字段一一对应。
var contentLogCols = []string{
	"request_id", "route", "client_request_headers", "client_request_body",
	"request_url", "request_headers", "request_body", "response_headers",
	"response_body", "created_at",
}

// UpsertContentLog 写入（或整行覆盖）一条内容捕获：重试多次时以最终落点的那次 attempt 为准。
//
// 与日聚合同一套写法——VALUES 与 SET 子句绑定同一份参数，于是两个后端只差一个冲突引导串。
// ContentLog 除主键外的列都是「赋值为新值」而非累加，所以 SET 子句不带自增。
func UpsertContentLog(db *gorm.DB, cl *ContentLog) error {
	return db.Exec(contentLogInsertSQL(dialectOf(db)), contentLogUpsertArgs(cl)...).Error
}

// contentLogInsertSQL 生成 content_log 的 UPSERT：占位符个数为 2*len(contentLogCols)-1
// （VALUES 一份 + SET 一份，主键 request_id 不参与赋值）。
func contentLogInsertSQL(d Dialect) string {
	var b strings.Builder
	b.WriteString("INSERT INTO content_log (")
	b.WriteString(strings.Join(contentLogCols, ", "))
	b.WriteString(")\nVALUES (")
	for i := range contentLogCols {
		if i > 0 {
			b.WriteString(",")
		}
		b.WriteString("?")
	}
	b.WriteString(") ")
	b.WriteString(d.ConflictUpdatePrefix([]string{"request_id"}))
	for i, col := range contentLogCols[1:] {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString(col + " = ?")
	}
	return b.String()
}

// contentLogUpsertArgs 与 contentLogInsertSQL 的占位符一一对应：先按 contentLogCols
// 给 VALUES，再跳过主键重复一遍给 SET。先建切片再各自 append，避免自引用 append 覆盖底层数组。
func contentLogUpsertArgs(cl *ContentLog) []any {
	values := []any{
		cl.RequestID, cl.Route, cl.ClientRequestHeaders, cl.ClientRequestBody,
		cl.RequestURL, cl.RequestHeaders, cl.RequestBody, cl.ResponseHeaders,
		cl.ResponseBody, cl.CreatedAt,
	}
	args := make([]any, 0, len(values)*2-1)
	args = append(args, values...)
	args = append(args, values[1:]...)
	return args
}
