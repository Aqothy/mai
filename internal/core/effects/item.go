package effects

import (
	"encoding/json"

	"github.com/Aqothy/maiD/internal/adapter"
	"github.com/Aqothy/maiD/internal/core/model"
)

// Fields is what the row of an item has for x's fields.
func Fields(x adapter.ItemUpsert) string {
	if x.Kind == model.ItemNotice {
		return text(x.Notice)
	}
	return x.Fields
}

// NoticeOf is what a notice's row says it tells.
func NoticeOf(fields string) (n adapter.Notice) {
	_ = json.Unmarshal([]byte(fields), &n) // our own
	return n
}
