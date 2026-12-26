package webui

import (
	"bytes"
	"regexp"
	"strings"
	"testing"
)

func TestEmbeddedClientRefreshesCSRFAndConsumesBoundedSearchPages(t *testing.T) {
	javascript, err := assets.ReadFile("static/app.js")
	if err != nil {
		t.Fatal(err)
	}
	source := string(javascript)
	refreshAt := strings.Index(source, `fetch("/session/csrf"`)
	runtimeAt := strings.Index(source, `api("/api/v1/runtime")`)
	if refreshAt < 0 || runtimeAt < 0 || refreshAt > runtimeAt {
		t.Fatalf("CSRF refresh/runtime wiring positions = %d/%d", refreshAt, runtimeAt)
	}
	for _, contract := range []string{`credentials: "same-origin"`, "csrfToken = await refreshCSRF()", "payload.nextOffset", "hit.snippet", "hit.snippetTruncated", "generation !== searchGeneration"} {
		if !strings.Contains(source, contract) {
			t.Fatalf("embedded JavaScript is missing %q", contract)
		}
	}
	if strings.Contains(source, "hit.content") {
		t.Fatal("embedded JavaScript still consumes unbounded hit.content")
	}
	for _, contract := range []string{
		`expectedRevision: documentItem.revision`, `"Idempotency-Key": attempt.key`,
		`method: "DELETE"`, `payload.nextCursor`, `/api/v1/documents/purge-status`,
		`payload.complete === true && payload.state === "complete"`, "没有进行中的清理", "重试清理",
		`/api/v1/documents/retry-ingestion`, "重试导入", "取消导入",
		`const maxUploadBytes = 4 * 1024 * 1024`, `payload.sweptBlobCandidates`,
		`/api/v1/ollama/probe`, `method: "PUT"`, `/api/v1/conversations/messages`, `/api/v1/answers?id=`,
		`"Idempotency-Key": attempt.key`, `body: attempt.body`, `answer.status === "pending"`,
		`answer.limitationCode === "OUTCOME_UNCERTAIN"`, `original.textContent = source.content`,
		`conversation.pendingAnswer`, `activeConversation.pendingAnswerId`, `askInFlight`, `askOutcomeUncertain`, `generation !== askGeneration`,
		`conversationControls.add({ conversation, select, remove })`, `questionBytes > 1024`, "删除并解除引用",
		`api("/api/v1/backups"`, `/api/v1/backups/status?operationId=`, `api("/api/v1/backups/cancel"`,
		`"Idempotency-Key": attempt.key`, `JSON.stringify({ destination: attempt.destination })`,
		`if (terminal) backupAttempt = null`, `status.state === "needs_attention"`,
		`byId("backup-destination").disabled = !backupAvailable || !terminal`,
		`byId("backup-destination").disabled = true`,
		`byId("backup-destination").value = backupAttempt.destination`,
		`if (!showBackupStatus(status)) await pollBackup(attempt.operationID, generation)`,
		`if (!attempt || attempt.operationID !== operationID || attempt.polling) return`,
		`backupAttempt !== attempt || attempt.operationID !== operationID`, `attempt.polling = false`,
		"如需重试，请重新提交相同目标，新请求会先检查受控暂存残留",
		"无法证明它由本次新请求创建；未将其冒充为新备份",
		`const questionCharacters = Array.from(question).length`,
		`questionCharacters < 3`,
		"未命中完整的连续原文短语；未调用回答模型。请核对查找词和资料范围。",
	} {
		if !strings.Contains(source, contract) {
			t.Fatalf("embedded product workflow is missing %q", contract)
		}
	}
	if strings.Contains(source, "/api/v1/documents?limit=100") {
		t.Fatal("embedded JavaScript still silently truncates the document catalog")
	}
	for _, generation := range []string{
		"const generation = ++documentGeneration",
		"const generation = ++collectionGeneration",
		"const generation = ++memberGeneration",
		"const generation = ++purgeGeneration",
		"const generation = ++conversationGeneration",
		"const generation = ++messageGeneration",
	} {
		if !strings.Contains(source, generation) {
			t.Fatalf("embedded catalog lacks monotonic in-flight guard %q", generation)
		}
	}
	if strings.Contains(source, "reset ? ++documentGeneration") || strings.Contains(source, "reset ? ++collectionGeneration") ||
		strings.Contains(source, "reset ? ++memberGeneration") || strings.Contains(source, "reset ? ++purgeGeneration") {
		t.Fatal("append requests can still share a generation and apply a stale cursor response")
	}

	var index bytes.Buffer
	if err := indexTemplate.Execute(&index, struct{ CSS, JS string }{CSS: "/assets/test.css", JS: "/assets/test.js"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(index.String(), `id="search-more"`) || !strings.Contains(index.String(), "hidden>加载更多结果") {
		t.Fatal("embedded shell does not expose a hidden continuation control")
	}
	if !strings.Contains(index.String(), `id="ask-question" maxlength="1024"`) || !strings.Contains(source, "最多 1024 UTF-8 字节") {
		t.Fatal("embedded Ask form does not expose the search-compatible question byte limit")
	}
	for _, disclosure := range []string{
		"自然问题模式先提取一个连续原文短语",
		"原文关键词模式直接用整段输入查找",
		"不支持同义语义检索",
		"没有命中时不会调用回答模型",
		"按连续原文匹配，不会自动拆词或扩写",
		"至少 3 个字符",
	} {
		if !strings.Contains(index.String(), disclosure) {
			t.Fatalf("embedded product boundary is missing %q", disclosure)
		}
	}
	if !strings.Contains(index.String(), "备份未加密") ||
		!strings.Contains(index.String(), "明文数据库与资料文件") ||
		!strings.Contains(index.String(), "磁盘加密和访问权限") {
		t.Fatal("embedded backup workflow does not disclose its plaintext boundary")
	}
	for _, id := range []string{`id="active-documents"`, `id="trashed-documents"`, `id="documents-more"`, `id="collections"`, `id="collection-members"`, `id="purges"`, `id="ollama-form"`, `id="conversations"`, `id="ask-form"`, `id="messages"`, `id="backup-form"`, `id="backup-destination"`, `id="backup-cancel"`} {
		if !strings.Contains(index.String(), id) {
			t.Fatalf("embedded shell is missing %s", id)
		}
	}
}

func TestModelConfigurationCopyDistinguishesAskFromAssistant(t *testing.T) {
	var index bytes.Buffer
	if err := indexTemplate.Execute(&index, struct{ CSS, JS string }{CSS: "/assets/test.css", JS: "/assets/test.js"}); err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{"问答模型 · Ollama", "负责把你的需求整理成搜索短语", "最多显示 8 条", "只查找一个非空资料集", "原文查找可独立使用"} {
		if !strings.Contains(index.String(), text) {
			t.Fatalf("model configuration scope disclosure is missing %q", text)
		}
	}
	if strings.Contains(index.String(), "使用上方保存的本地模型") {
		t.Fatal("assistant copy incorrectly requires the legacy Ask model")
	}
	javascript, err := assets.ReadFile("static/app.js")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(javascript), "当前未配置 AI 模型") || strings.Contains(string(javascript), `["AI 模型",`) {
		t.Fatal("Ask configuration is still described as global AI availability")
	}
}

func TestEmbeddedUIContainsNoInternalIdentifierLabels(t *testing.T) {
	index := renderTestIndex(t)
	javascript, err := assets.ReadFile("static/app.js")
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{
		"集合 ID", "资料集 ID", "文档 ID", "资料 ID", "会话 ID", "消息 ID",
		"版本 ID", "片段 ID", "范围集合 ID", "修订号", "内容哈希", "排序分值",
		"任务 ID", "模型配置版本", "提示词版本", "提示词摘要", "规划服务", "技术详情",
		"幂等键", "游标", "查找计划", "生成计划", "执行计划",
	} {
		if strings.Contains(index, forbidden) || strings.Contains(string(javascript), forbidden) {
			t.Fatalf("ordinary UI still exposes internal label %q", forbidden)
		}
	}
}

func TestFindPageHasOnePrimaryRetrievalFlow(t *testing.T) {
	index := renderTestIndex(t)
	findAt := strings.Index(index, `data-workspace-view="find"`)
	libraryAt := strings.Index(index, `data-workspace-view="library"`)
	if findAt < 0 || libraryAt <= findAt {
		t.Fatal("find/library workspace boundaries are missing")
	}
	find := index[findAt:libraryAt]
	searchAt := strings.Index(find, `id="search-form"`)
	helperAt := strings.Index(find, `class="panel helper-fold"`)
	if searchAt < 0 || helperAt < 0 || searchAt > helperAt {
		t.Fatal("literal source search is not the primary find flow")
	}
	for _, text := range []string{"找原文", "查找原文", "不知道准确关键词？", "整理搜索词"} {
		if !strings.Contains(find, text) {
			t.Fatalf("find flow is missing %q", text)
		}
	}
	for _, legacy := range []string{"已经知道关键词？", "生成查找计划", "查看查找计划", "确认并搜索", "alternative-search"} {
		if strings.Contains(index, legacy) {
			t.Fatalf("legacy find flow remains in the shell: %q", legacy)
		}
	}
	sidebarEnd := strings.Index(index, `</aside>`)
	if sidebarEnd < 0 {
		t.Fatal("sidebar boundary is missing")
	}
	sidebar := index[:sidebarEnd]
	for _, collectionControl := range []string{`id="collections"`, `id="collection-form"`, `id="refresh-collections"`} {
		if strings.Contains(sidebar, collectionControl) {
			t.Fatalf("collection management still clutters the global sidebar: %s", collectionControl)
		}
		if !strings.Contains(index[libraryAt:], collectionControl) {
			t.Fatalf("library is missing collection control %s", collectionControl)
		}
	}
}

func TestStaticDOMReferencesRemainValidAfterLegacyRemoval(t *testing.T) {
	index := renderTestIndex(t)
	javascript, err := assets.ReadFile("static/app.js")
	if err != nil {
		t.Fatal(err)
	}
	byID := regexp.MustCompile(`byId\("([^"]+)"\)`)
	for _, match := range byID.FindAllStringSubmatch(string(javascript), -1) {
		if !strings.Contains(index, `id="`+match[1]+`"`) {
			t.Errorf("JavaScript references missing DOM id %q", match[1])
		}
	}
	for _, expression := range []*regexp.Regexp{
		regexp.MustCompile(`for="([^"]+)"`),
		regexp.MustCompile(`aria-labelledby="([^"]+)"`),
	} {
		for _, match := range expression.FindAllStringSubmatch(index, -1) {
			for _, id := range strings.Fields(match[1]) {
				if !strings.Contains(index, `id="`+id+`"`) {
					t.Errorf("markup references missing DOM id %q", id)
				}
			}
		}
	}
	panels := map[string]bool{}
	for _, match := range regexp.MustCompile(`data-workspace-view="([^"]+)"`).FindAllStringSubmatch(index, -1) {
		panels[match[1]] = true
	}
	for _, match := range regexp.MustCompile(`data-view="([^"]+)"`).FindAllStringSubmatch(index, -1) {
		if !panels[match[1]] {
			t.Errorf("navigation references missing workspace view %q", match[1])
		}
	}
}

func TestRemovedLegacyUIHasNoHTMLJSOrCSSHooks(t *testing.T) {
	index := renderTestIndex(t)
	javascript, err := assets.ReadFile("static/app.js")
	if err != nil {
		t.Fatal(err)
	}
	css, err := assets.ReadFile("static/app.css")
	if err != nil {
		t.Fatal(err)
	}
	all := index + "\n" + string(javascript) + "\n" + string(css)
	for _, hook := range []string{
		"alternative-search", "collection-nav", "technical-details", "technicalDetails(",
		"sidebar-heading", "sidebar-status", "create-collection", ".sr-only", "retrieval-details",
		"conversation-list", "ask-panel", ".form-footer button > span",
	} {
		if strings.Contains(all, hook) {
			t.Fatalf("removed legacy UI hook remains: %q", hook)
		}
	}
}

func renderTestIndex(t *testing.T) string {
	t.Helper()
	var index bytes.Buffer
	if err := indexTemplate.Execute(&index, struct{ CSS, JS string }{CSS: "/assets/test.css", JS: "/assets/test.js"}); err != nil {
		t.Fatal(err)
	}
	return index.String()
}

func TestEmbeddedClientBindsImmutableMutationAttemptsAndFreezesAskReplay(t *testing.T) {
	javascript, err := assets.ReadFile("static/app.js")
	if err != nil {
		t.Fatal(err)
	}
	source := string(javascript)
	for _, legacy := range []string{"uploadKey", "collectionKey", "conversationKey"} {
		if strings.Contains(source, legacy) {
			t.Fatalf("embedded client retains legacy unbound key %q", legacy)
		}
	}
	for _, contract := range []string{
		"const definiteMutationCodes = new Set([",
		"function definiteMutationFailure(error)",
		"return definiteMutationCodes.has(error.code);",
		`byId("ask-question").disabled = editingLocked`,
		`byId("ask-collection").disabled = editingLocked`,
		`conversationControls.add({ conversation, select, remove })`,
		`if (askReplayLocked()) {`,
		`if (conversationInFlight || askReplayLocked()) {`,
	} {
		if !strings.Contains(source, contract) {
			t.Fatalf("embedded client is missing mutation-attempt contract %q", contract)
		}
	}

	upload := javascriptSection(t, source,
		`function updateUploadAttemptAvailability()`, `async function loadSearchPage`)
	assertJSContracts(t, "upload", upload, []string{
		`uploadAttempt = Object.freeze({`,
		`const attempt = uploadAttempt`,
		`"Idempotency-Key": attempt.key`,
		`encodeTextHeader(attempt.title)`,
		`encodeTextHeader(attempt.filename)`,
		`body: attempt.file`,
		`throw new Error("本地服务返回了无效的上传结果。")`,
		`if (!admitted && definiteMutationFailure(error)) clearUploadAttempt()`,
		`uploadAttempt === attempt`,
	})
	assertFrozenSendReadsNoLiveInput(t, "upload", upload, `const attempt = uploadAttempt`,
		[]string{`byId("title").value`, `byId("file").files[0]`})

	collection := javascriptSection(t, source,
		`function updateCollectionAttemptAvailability()`, `async function loadMembers`)
	assertJSContracts(t, "collection", collection, []string{
		`collectionAttempt = Object.freeze({`,
		`body: JSON.stringify({ name })`,
		`const attempt = collectionAttempt`,
		`"Idempotency-Key": attempt.key`,
		`body: attempt.body`,
		`const collection = payload && payload.collection`,
		`collection.name !== attempt.name`,
		`throw new Error("本地服务返回了无效的资料集结果。")`,
		`if (definiteMutationFailure(error)) clearCollectionAttempt()`,
		`collectionAttempt === attempt`,
	})
	assertFrozenSendReadsNoLiveInput(t, "collection", collection, `const attempt = collectionAttempt`,
		[]string{`JSON.stringify({ name: byId(`})
	assertJSOrder(t, "collection", collection, `const attempt = collectionAttempt`,
		`const collection = payload && payload.collection`, `clearCollectionAttempt();`)

	conversation := javascriptSection(t, source,
		`function clearConversationAttempt()`, `async function deleteConversation`)
	assertJSContracts(t, "conversation", conversation, []string{
		`conversationAttempt = Object.freeze({`,
		`body: JSON.stringify({ title })`,
		`const attempt = conversationAttempt`,
		`"Idempotency-Key": attempt.key`,
		`body: attempt.body`,
		`const conversation = payload && payload.conversation`,
		`conversation.title !== attempt.title`,
		`throw new Error("本地服务返回了无效的会话结果。")`,
		`if (definiteMutationFailure(error)) clearConversationAttempt()`,
		`conversationAttempt === attempt`,
	})
	assertFrozenSendReadsNoLiveInput(t, "conversation", conversation, `const attempt = conversationAttempt`,
		[]string{`body: JSON.stringify({ title: byId(`})
	assertJSOrder(t, "conversation", conversation, `const attempt = conversationAttempt`,
		`const conversation = payload && payload.conversation`, `clearConversationAttempt();`)

	askControls := javascriptSection(t, source,
		`function askReplayLocked()`, `async function loadOllamaConfiguration`)
	ask := javascriptSection(t, source,
		`async function submitAskAnswer(event)`, `byId("documents-more").addEventListener`)
	assertJSContracts(t, "Ask", ask, []string{
		`askAttempt = Object.freeze({`,
		`body: JSON.stringify(requestBody)`,
		`question,`,
		`scope`,
		`const attempt = askAttempt`,
		`restoreAskAttemptInputs(attempt)`,
		`"Idempotency-Key": attempt.key`,
		`body: attempt.body`,
		`const answer = payload && payload.answer`,
		`answer.conversationId !== attempt.conversationID`,
		`answer.question !== attempt.question`,
		`) !== attempt.scope`,
		`throw new Error("本地服务返回了无效的问答结果。")`,
		`admittedAnswer = answer`,
		`if (admittedAnswer !== null) {`,
		`answerStateText(admittedAnswer)`,
		`if (definiteMutationFailure(error)) {`,
		`askOutcomeUncertain = true`,
	})
	if !strings.Contains(askControls, `askAttempt !== null && (askInFlight || askOutcomeUncertain ||`) {
		t.Fatal("Ask visible-input lock is not bound to the retained uncertain attempt")
	}
	assertFrozenSendReadsNoLiveInput(t, "Ask", ask, `const attempt = askAttempt`,
		[]string{`byId("ask-question").value`, `byId("ask-collection").value.trim()`})
	assertJSOrder(t, "Ask admission", ask, `const attempt = askAttempt`,
		`const answer = payload && payload.answer`, `admittedAnswer = answer`,
		`startAnswerPoll(answer.id, attempt.conversationID)`,
		`await Promise.all([loadMessages(true), loadConversations(true)])`)
	admittedFailure := javascriptSection(t, ask, `if (admittedAnswer !== null) {`,
		"byId(\"ask-status\").textContent = `${error.message}")
	if strings.Contains(admittedFailure, "askAttempt = null") ||
		strings.Contains(admittedFailure, "askOutcomeUncertain = true") {
		t.Fatal("Ask catalog-refresh failure reclassifies or releases an already admitted attempt")
	}
	assertJSContracts(t, "Ask admitted refresh failure", admittedFailure, []string{
		`问题已提交；目录暂时无法刷新，仍在等待回答。`, `showToast(error)`, `return;`,
	})

	for name, section := range map[string]string{
		"upload": upload, "collection": collection, "conversation": conversation, "Ask": ask,
	} {
		if count := strings.Count(section, "crypto.randomUUID()"); count != 1 {
			t.Fatalf("%s attempt creates %d idempotency keys, want exactly one", name, count)
		}
	}
}

func javascriptSection(t *testing.T, source, start, end string) string {
	t.Helper()
	startAt := strings.Index(source, start)
	if startAt < 0 {
		t.Fatalf("JavaScript section start %q is missing", start)
	}
	endAt := strings.Index(source[startAt:], end)
	if endAt < 0 {
		t.Fatalf("JavaScript section end %q is missing after %q", end, start)
	}
	return source[startAt : startAt+endAt]
}

func assertJSContracts(t *testing.T, name, section string, contracts []string) {
	t.Helper()
	for _, contract := range contracts {
		if !strings.Contains(section, contract) {
			t.Fatalf("%s attempt is missing %q", name, contract)
		}
	}
}

func assertFrozenSendReadsNoLiveInput(t *testing.T, name, section, sendStart string, forbidden []string) {
	t.Helper()
	startAt := strings.Index(section, sendStart)
	if startAt < 0 {
		t.Fatalf("%s send boundary %q is missing", name, sendStart)
	}
	send := section[startAt:]
	for _, value := range forbidden {
		if strings.Contains(send, value) {
			t.Fatalf("%s send still reads live input %q after freezing its attempt", name, value)
		}
	}
}

func assertJSOrder(t *testing.T, name, section string, contracts ...string) {
	t.Helper()
	position := 0
	for _, contract := range contracts {
		next := strings.Index(section[position:], contract)
		if next < 0 {
			t.Fatalf("%s attempt is missing ordered contract %q", name, contract)
		}
		position += next + len(contract)
	}
}

func TestEmbeddedClientResumesPendingAnswerPollingAfterConversationSelection(t *testing.T) {
	javascript, err := assets.ReadFile("static/app.js")
	if err != nil {
		t.Fatal(err)
	}
	source := string(javascript)
	selectStart := strings.Index(source, "async function selectConversation")
	loadStart := strings.Index(source, "async function loadConversations")
	if selectStart < 0 || loadStart < 0 {
		t.Fatal("embedded conversation functions are not discoverable")
	}
	selectEnd := strings.Index(source[selectStart:], `byId("conversation-form")`)
	loadEnd := strings.Index(source[loadStart:], "function updateActiveConversationLabel")
	if selectEnd < 0 || loadEnd < 0 {
		t.Fatal("embedded conversation functions are not discoverable")
	}
	if !strings.Contains(source[selectStart:selectStart+selectEnd], "syncActiveConversationPoll()") ||
		!strings.Contains(source[loadStart:loadStart+loadEnd], "syncActiveConversationPoll()") ||
		!strings.Contains(source, "startAnswerPoll(activeConversation.pendingAnswerId, activeConversation.id)") ||
		!strings.Contains(source, `/api/v1/answers?id=${encodeURIComponent(answerID)}`) {
		t.Fatal("pending conversation selection/refresh does not resume answer-ID polling")
	}
}

func TestEmbeddedClientDoesNotClaimSemanticCitationVerification(t *testing.T) {
	javascript, err := assets.ReadFile("static/app.js")
	if err != nil {
		t.Fatal(err)
	}
	source := string(javascript)
	for _, overclaim := range []string{"验证引用", "引用已验证", "语义验证", "事实核验"} {
		if strings.Contains(source, overclaim) {
			t.Fatalf("embedded client overclaims citation assurance with %q", overclaim)
		}
	}
	for _, honestBoundary := range []string{
		"可点击引用编号核对原文",
		"内容是否支持结论仍需自行判断",
	} {
		if !strings.Contains(source, honestBoundary) {
			t.Fatalf("embedded client is missing structural citation boundary %q", honestBoundary)
		}
	}
}
