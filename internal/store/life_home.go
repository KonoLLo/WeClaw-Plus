package store

import (
	"encoding/json"
	"strings"
)

// 家居与随身物品的唯一权威源就是 life_profile.home_json / items_json。
// 其它地方（记忆、快照）只能引用，不得再各存一份同一事实。

type LifeHome struct {
	Place string `json:"place"`
	Day   string `json:"day,omitempty"`
}

type LifeItem struct {
	Name string `json:"name"`
	From string `json:"from,omitempty"`
	Day  string `json:"day,omitempty"`
}

const (
	lifeHomePlaceRunes = 40
	lifeItemNameRunes  = 30
	lifeItemsCap       = 20
)

func DecodeLifeHome(raw string) LifeHome {
	var home LifeHome
	if strings.TrimSpace(raw) == "" {
		return home
	}
	if json.Unmarshal([]byte(raw), &home) != nil {
		return LifeHome{}
	}
	home.Place = truncateLifeRunes(strings.TrimSpace(home.Place), lifeHomePlaceRunes)
	return home
}

// DecodeLifeItems 容错两种历史形状：对象数组与纯字符串数组。
func DecodeLifeItems(raw string) []LifeItem {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var items []LifeItem
	if json.Unmarshal([]byte(raw), &items) == nil && len(items) > 0 {
		out := make([]LifeItem, 0, len(items))
		for _, item := range items {
			if name := strings.TrimSpace(item.Name); name != "" {
				item.Name = truncateLifeRunes(name, lifeItemNameRunes)
				out = append(out, item)
			}
		}
		return out
	}
	var names []string
	if json.Unmarshal([]byte(raw), &names) != nil {
		return nil
	}
	out := make([]LifeItem, 0, len(names))
	for _, name := range names {
		if name = strings.TrimSpace(name); name != "" {
			out = append(out, LifeItem{Name: truncateLifeRunes(name, lifeItemNameRunes)})
		}
	}
	return out
}

// MergeLifeHome 只在新值非空时覆盖；空值保留旧的家，避免模型漏字段把家抹掉。
func MergeLifeHome(raw, place, day string) string {
	home := DecodeLifeHome(raw)
	place = truncateLifeRunes(strings.TrimSpace(place), lifeHomePlaceRunes)
	if place != "" && place != home.Place {
		home.Place = place
		home.Day = day
	}
	data, _ := json.Marshal(home)
	return string(data)
}

// MergeLifeItems 按名字去重、重复出现视为最近一次使用（移到末尾），
// 超过上限丢最旧的。返回的 JSON 永远可解析。
func MergeLifeItems(raw string, names []string, from, day string) string {
	items := DecodeLifeItems(raw)
	index := make(map[string]int, len(items))
	for i, item := range items {
		index[item.Name] = i
	}
	for _, name := range names {
		name = truncateLifeRunes(strings.TrimSpace(name), lifeItemNameRunes)
		if name == "" {
			continue
		}
		item := LifeItem{Name: name, From: truncateLifeRunes(strings.TrimSpace(from), 12), Day: day}
		if i, ok := index[name]; ok {
			items = append(items[:i], items[i+1:]...)
			index = rebuildLifeItemIndex(items)
		}
		items = append(items, item)
		index[name] = len(items) - 1
	}
	if len(items) > lifeItemsCap {
		items = items[len(items)-lifeItemsCap:]
	}
	data, _ := json.Marshal(items)
	return string(data)
}

func rebuildLifeItemIndex(items []LifeItem) map[string]int {
	index := make(map[string]int, len(items))
	for i, item := range items {
		index[item.Name] = i
	}
	return index
}

func truncateLifeRunes(text string, limit int) string {
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	return string(runes[:limit])
}
