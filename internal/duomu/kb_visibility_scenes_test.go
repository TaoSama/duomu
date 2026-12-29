package duomu

import (
	"net/http"
	"strings"
)

type comboScene struct {
	// build returns the hidden archive, a node linked to it and what stays visible.
	build func(c kbCombo) (hidden, owner string)
}

func (c kbCombo) merge(primary, merged, kind string) string {
	c.Helper()
	id, err := c.kb.mergeObjects(primary, merged, kind)
	c.check(err)
	return id
}

func (c kbCombo) unmerge(id string) {
	c.Helper()
	c.post("/api/kb/merges/unmerge", "", kbBody{"merge_id": id}, http.StatusOK)
}

// Two rooms from different sources, so that one of them can be forgotten.
func (c kbCombo) rooms() (public, secret string) {
	c.Helper()
	public = kbObjectIDFor(c.say("ext:wechat", "open1", "p1", "Alice", comboPublic+"原话"))
	secret = kbObjectIDFor(c.say("ext:larkx", "secret1", "s1", "Bob", comboSecret+"原话"))
	return public, secret
}

var comboScenes = map[string]comboScene{
	"chat split": {func(c kbCombo) (string, string) {
		a, b := c.rooms()
		c.distill(a, kbKindChat, comboPublic, "前")
		id := c.merge(a, b, kbKindChat)
		c.say("ext:larkx", "secret1", "s2", "Carol", comboSecret+"合并期原话 "+comboURL)
		c.distill(a, kbKindChat, comboSecret, "中")
		c.logLine("work", a, comboSecret+"进展")
		c.unmerge(id)
		return b, "work"
	}},
	"chat split after a line was filed late": {func(c kbCombo) (string, string) {
		a, b := c.rooms()
		id := c.merge(a, b, kbKindChat)
		if got := c.reingest(c.failLine("ext:larkx", "secret1", comboSecret+"补回 "+comboURL)); !strings.Contains(got, `"stored":1`) {
			c.Errorf("late line: %s", got)
		}
		c.unmerge(id)
		return b, "work"
	}},
	"chat split hidden by the primary": {func(c kbCombo) (string, string) {
		a, b := c.rooms()
		id := c.merge(b, a, kbKindChat)
		c.distill(b, kbKindChat, comboSecret, "中")
		c.logLine("work", b, comboSecret+"进展")
		c.unmerge(id)
		return b, "work"
	}},
	"chat nested split": {func(c kbCombo) (string, string) {
		a, b := c.rooms()
		m := kbObjectIDFor(c.say("ext:wechat", "middle", "m1", "Alice", comboPublic+"中间"))
		inner := c.merge(m, b, kbKindChat)
		outer := c.merge(a, m, kbKindChat)
		c.distill(a, kbKindChat, comboSecret, "中")
		c.logLine("work", a, comboSecret+"进展")
		c.unmerge(inner)
		c.unmerge(outer)
		return b, "work"
	}},
	"chat nested split outside in": {func(c kbCombo) (string, string) {
		a, b := c.rooms()
		m := kbObjectIDFor(c.say("ext:wechat", "middle", "m1", "Alice", comboPublic+"中间"))
		inner := c.merge(m, b, kbKindChat)
		outer := c.merge(a, m, kbKindChat)
		c.distill(a, kbKindChat, comboSecret, "中")
		c.logLine("work", a, comboSecret+"进展")
		c.unmerge(outer)
		c.unmerge(inner)
		return b, "work"
	}},
	"chat merged elsewhere afterwards": {func(c kbCombo) (string, string) {
		a, b := c.rooms()
		id := c.merge(a, b, kbKindChat)
		c.distill(a, kbKindChat, comboSecret, "中")
		c.logLine("work", a, comboSecret+"进展")
		c.unmerge(id)
		d := kbObjectIDFor(c.say("ext:larkx", "secret2", "d1", "Bob", comboSecret+"新家"))
		c.merge(d, b, kbKindChat)
		return d, "work"
	}},
	"document split": {func(c kbCombo) (string, string) {
		a, b := c.rooms()
		for doc, chat := range map[string]string{"docA": a, "docB": b} {
			seedKBNode(c.T, c.Super, doc, kbKindDoc, "文档"+doc)
			c.exec("INSERT INTO kb_items(object_id,item_kind,canonical_url,source,source_chat_id) VALUES(?,'doc',?,'ext:larkx',?)", doc, "https://example.com/"+doc, chat)
			seedKBLink(c.T, c.Super, doc, chat, kbDerivedLinkRelation)
		}
		id := c.merge("docA", "docB", kbKindDoc)
		c.distill("docA", kbKindDoc, comboSecret, "中")
		c.logLine("work", "docA", comboSecret+"进展")
		c.unmerge(id)
		return b, "docB"
	}},
	"project folded": {func(c kbCombo) (string, string) {
		_, b := c.rooms()
		seedKBNode(c.T, c.Super, "side", kbKindProject, "支线")
		seedKBLink(c.T, c.Super, "side", b, kbDerivedLinkRelation)
		c.logLine("side", b, comboSecret+"支线进展")
		c.refresh("side")
		c.merge("work", "side", kbKindProject)
		return b, "work"
	}},
	"project split": {func(c kbCombo) (string, string) {
		_, b := c.rooms()
		seedKBNode(c.T, c.Super, "side", kbKindProject, "支线")
		seedKBLink(c.T, c.Super, "side", b, kbDerivedLinkRelation)
		c.logLine("side", b, comboSecret+"支线进展")
		c.refresh("side")
		id := c.merge("work", "side", kbKindProject)
		c.refresh("work")
		c.distill("work", kbKindProject, comboSecret, "中")
		c.unmerge(id)
		c.refresh("work")
		return b, "side"
	}},
	"person folded": {func(c kbCombo) (string, string) {
		_, b := c.rooms()
		return b, c.twin(b, false)
	}},
	"person split": {func(c kbCombo) (string, string) {
		_, b := c.rooms()
		return b, c.twin(b, true)
	}},
	"topic folded": {func(c kbCombo) (string, string) {
		_, b := c.rooms()
		c.distill(b, kbKindChat, comboSecret, "旧")
		c.merge("auto-topic-"+kbHash(kbNormName("共同主题")), "auto-topic-"+kbHash(kbNormName(comboSecret+"标题旧")), kbKindTopic)
		c.acceptPending("共同主题")
		return b, "auto-topic-" + kbHash(kbNormName("共同主题"))
	}},
	"topic split": {func(c kbCombo) (string, string) {
		_, b := c.rooms()
		c.distill(b, kbKindChat, comboSecret, "旧")
		id := c.merge("auto-topic-"+kbHash(kbNormName("共同主题")), "auto-topic-"+kbHash(kbNormName(comboSecret+"标题旧")), kbKindTopic)
		c.acceptPending("共同主题")
		c.unmerge(id)
		return b, "auto-topic-" + kbHash(kbNormName("共同主题"))
	}},
}

// twin folds a person whose private chat is the hidden one into another.
func (c kbCombo) twin(chat string, split bool) string {
	c.Helper()
	c.exec("UPDATE kb_entity_meta SET one_line=? WHERE object_id=?", comboSecret+"私聊概要", chat)
	c.exec("INSERT OR IGNORE INTO kb_entity_meta(object_id,one_line) VALUES(?,?)", chat, comboSecret+"私聊概要")
	seedKBNode(c.T, c.Super, "human", kbKindPerson, "同事")
	seedKBNode(c.T, c.Super, "alias", kbKindPerson, "同事小号")
	seedKBLink(c.T, c.Super, "human", kbSafeID("ext:wechat-open1"), kbDerivedLinkRelation)
	seedKBLink(c.T, c.Super, "alias", chat, kbDerivedLinkRelation)
	c.refresh("human")
	c.refresh("alias")
	id := c.merge("human", "alias", kbKindPerson)
	c.refresh("human")
	if split {
		c.unmerge(id)
		return "alias"
	}
	return "human"
}
