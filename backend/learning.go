package main

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/http"
	"slices"
)

//go:embed deck/learning.json
var learningData []byte

//go:embed deck/learning-examples.json
var learningExamples []byte

type deckInfo struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Group   string `json:"group"`
	Source  string `json:"source"`
	Total   int    `json:"total"`
	Learned int    `json:"learned"`
}

var deckList = []deckInfo{
	{ID: "core", Name: "通用核心 3000", Group: "通用学习", Source: "ECDICT 词频"},
	{ID: "primary", Name: "小学基础 505", Group: "校内学习", Source: "义务教育英语课程标准 2022 · 二级"},
	{ID: "compulsory", Name: "义务教育 1600", Group: "校内学习", Source: "义务教育英语课程标准 2022 · 附录 3"},
	{ID: "high", Name: "高中课标词汇", Group: "校内学习", Source: "高中课标词表"},
	{ID: "cet4", Name: "大学英语四级（CET-4）", Group: "国内考试", Source: "ECDICT 四级标签"},
	{ID: "cet6", Name: "大学英语六级（CET-6）", Group: "国内考试", Source: "ECDICT 六级标签与四级词汇"},
	{ID: "graduate", Name: "考研英语", Group: "国内考试", Source: "ECDICT 考研标签"},
	{ID: "ket", Name: "KET（A2 Key）", Group: "国际考试", Source: "Cambridge English A2 Key 备考选词"},
	{ID: "toefl", Name: "托福备考词汇", Group: "国际考试", Source: "ECDICT 托福备考标签"},
	{ID: "ielts", Name: "雅思备考词汇", Group: "国际考试", Source: "ECDICT 雅思备考标签"},
}

func loadLearning(core *Deck, dict Dict) (*Deck, map[string]*Deck, error) {
	var data struct {
		Memberships map[string][]string
		Words       []Word
		Dict        Dict
		Patches     map[string]Word
	}
	if err := json.Unmarshal(learningData, &data); err != nil {
		return nil, nil, err
	}
	var examples map[string][]Example
	if err := json.Unmarshal(learningExamples, &examples); err != nil {
		return nil, nil, fmt.Errorf("解析公共例句补充失败: %w", err)
	}
	for i, word := range core.Words {
		if replacement, ok := data.Patches[word.W]; ok {
			core.Words[i] = replacement
		}
	}
	core.index()
	core.Name = deckList[0].Name
	core.moderated = true
	clear(dict)
	for w, entry := range data.Dict {
		dict[w] = entry
	}
	all := &Deck{Words: append(slices.Clone(core.Words), data.Words...)}
	// 学习词库按词头共用补充例句；视频直接使用原核心词卡。
	for i := range all.Words {
		word := &all.Words[i]
		if extra := examples[word.W]; len(word.Ex) < 5 && len(extra) > 0 {
			word.Ex = append(slices.Clone(word.Ex), extra[:min(len(extra), 5-len(word.Ex))]...)
		}
	}
	all.index()
	learningCore := &Deck{ID: core.ID, Name: core.Name, Words: all.Words[:len(core.Words)]}
	learningCore.index()
	decks := map[string]*Deck{"core": learningCore}
	for _, info := range deckList[1:] {
		keys := data.Memberships[info.ID]
		if len(keys) == 0 {
			return nil, nil, fmt.Errorf("词库 %s 没有词条", info.ID)
		}
		d := &Deck{ID: info.ID, Name: info.Name, Words: make([]Word, 0, len(keys))}
		for _, key := range keys {
			word := all.Get(key)
			if word == nil {
				return nil, nil, fmt.Errorf("词库 %s 缺少 %s", info.ID, key)
			}
			w := *word
			w.N = len(d.Words) + 1
			d.Words = append(d.Words, w)
		}
		d.index()
		decks[info.ID] = d
	}
	return all, decks, nil
}

func (h *handlers) learningDeck(st Settings) *Deck {
	if d := h.decks[st.DeckID]; d != nil {
		return d
	}
	return h.decks["core"]
}

func (h *handlers) registerLearning(api *http.ServeMux) {
	api.HandleFunc("GET /api/vocab/decks", func(w http.ResponseWriter, r *http.Request) {
		byDeck, err := h.store.LearnedByDeck(r.Context(), userID(r))
		if fail(w, err) {
			return
		}
		decks := make([]deckInfo, 0, len(h.decks))
		for _, info := range deckList {
			if d := h.decks[info.ID]; d != nil {
				info.Total = len(d.Words)
				for _, word := range d.Words {
					if byDeck[info.ID][word.W] {
						info.Learned++
					}
				}
				decks = append(decks, info)
			}
		}
		writeJSON(w, http.StatusOK, decks)
	})
	api.HandleFunc("PUT /api/vocab/learning", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Deck      string `json:"deck"`
			PlanWords int    `json:"planWords"`
			Complete  bool   `json:"complete"`
		}
		if !decode(w, r, &in) {
			return
		}
		if h.decks[in.Deck] == nil || in.PlanWords < 0 || in.PlanWords > 100 {
			writeError(w, http.StatusBadRequest, "请选择有效词库和每次学习词数")
			return
		}
		user := userID(r)
		st, err := h.store.Settings(r.Context(), user)
		if fail(w, err) {
			return
		}
		if st.DeckID != in.Deck {
			if st.DeckStarts == nil {
				st.DeckStarts = map[string]int{}
			}
			st.DeckStarts[st.DeckID] = st.StartN
			st.DeckID = in.Deck
			st.StartN = st.DeckStarts[in.Deck]
		}
		if in.PlanWords > 0 {
			st.PlanWords = in.PlanWords
		}
		st.Guided = st.Guided || in.Complete
		st, err = h.store.SaveSettings(r.Context(), user, st)
		if !fail(w, err) {
			writeJSON(w, http.StatusOK, st)
		}
	})
	api.HandleFunc("GET /api/vocab/placement", func(w http.ResponseWriter, r *http.Request) {
		type question struct {
			Word    string   `json:"word"`
			Options []string `json:"options"`
			Answer  string   `json:"answer"`
			Level   int      `json:"level"`
		}
		out := []question{}
		used := map[string]bool{}
		rng := rand.New(rand.NewPCG(rand.Uint64(), rand.Uint64()))
		levels := []string{"primary", "compulsory", "high", "cet4", "cet6"}
		for level, id := range levels {
			d := h.decks[id]
			if d == nil {
				continue
			}
			var lower *Deck
			if level > 0 {
				lower = h.decks[levels[level-1]]
			}
			added := 0
			for _, i := range rng.Perm(len(d.Words)) {
				x := &d.Words[i]
				if used[x.W] || (lower != nil && lower.Has(x.W)) || len(x.Zh) == 0 {
					continue
				}
				choices := []string{x.Zh[0]}
				for _, option := range options(h.deck.meaningDistractors(h.deck.Get(x.W), rng)) {
					if option.Zh != "" && !slices.Contains(choices, option.Zh) {
						choices = append(choices, option.Zh)
					}
				}
				if len(choices) != 4 {
					continue
				}
				rng.Shuffle(4, func(i, j int) { choices[i], choices[j] = choices[j], choices[i] })
				out = append(out, question{x.W, choices, x.Zh[0], level})
				used[x.W] = true
				added++
				if added == 4 {
					break
				}
			}
		}
		writeJSON(w, http.StatusOK, out)
	})
}
