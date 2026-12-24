package telegram

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/samouraiworld/gnomonitoring/backend/internal/database"

	"gorm.io/gorm"
)

var telegramHTTPClient = &http.Client{Timeout: 10 * time.Second}

// telegramAPIBaseURL is the Telegram Bot API base URL. It is a package
// variable (not a const) so tests can point it at an httptest server.
var telegramAPIBaseURL = "https://api.telegram.org"

//	type chat struct {
//		ID int64 `json:"id"`
//	}
//
//	type message struct {
//		Chat chat `json:"chat"`
//	}
type chat struct {
	ID   int64  `json:"id"`
	Type string `json:"type"` // optional but useful (private/group/...)
}

type message struct {
	MessageID int        `json:"message_id"`
	Chat      chat       `json:"chat"`
	Text      string     `json:"text"`
	Entities  []tgEntity `json:"entities"`
}
type callbackQuery struct {
	ID      string   `json:"id"`
	Message *message `json:"message,omitempty"`
	Data    string   `json:"data"`
}
type update struct {
	UpdateID      int            `json:"update_id"`
	Message       *message       `json:"message,omitempty"`
	ChannelPost   *message       `json:"channel_post,omitempty"`
	CallbackQuery *callbackQuery `json:"callback_query,omitempty"`
	MyChatMember  *chatMemberUpd `json:"my_chat_member,omitempty"`
}

// chatMemberUpd is the bot's own membership change in a chat: blocked or
// unblocked by a user, removed from or added to a group.
type chatMemberUpd struct {
	Chat          chat `json:"chat"`
	NewChatMember struct {
		Status string `json:"status"`
	} `json:"new_chat_member"`
}
type updatesResp struct {
	Ok     bool     `json:"ok"`
	Result []update `json:"result"`
}
type tgEntity struct {
	Type   string `json:"type"`   // "bot_command"
	Offset int    `json:"offset"` // position in msg.Text
	Length int    `json:"length"`
}

type InlineKeyboardButton struct {
	Text         string `json:"text"`
	CallbackData string `json:"callback_data,omitempty"`
	URL          string `json:"url,omitempty"`
}

type InlineKeyboardMarkup struct {
	InlineKeyboard [][]InlineKeyboardButton `json:"inline_keyboard"`
}

// telegramChunkLen is the size SendMessageTelegramChunked splits at, below
// Telegram's 4096-char limit to leave headroom for HTML encoding overhead.
const telegramChunkLen = 4000

// splitTelegramChunks splits text at newline boundaries into chunks of at
// most telegramChunkLen bytes (a single longer line stays one chunk).
func splitTelegramChunks(text string) []string {
	var chunks []string
	var chunk strings.Builder
	for _, line := range strings.Split(text, "\n") {
		// +1 for the newline we'll re-add
		if chunk.Len()+len(line)+1 > telegramChunkLen && chunk.Len() > 0 {
			chunks = append(chunks, chunk.String())
			chunk.Reset()
		}
		if chunk.Len() > 0 {
			chunk.WriteByte('\n')
		}
		chunk.WriteString(line)
	}
	if chunk.Len() > 0 {
		chunks = append(chunks, chunk.String())
	}
	return chunks
}

// SendMessageTelegramChunked splits text at newline boundaries and sends
// multiple messages if the content exceeds Telegram's 4096-char limit.
func SendMessageTelegramChunked(botToken string, chatID int64, text string) error {
	for _, chunk := range splitTelegramChunks(text) {
		if err := SendMessageTelegram(botToken, chatID, chunk); err != nil {
			return err
		}
	}
	return nil
}

func SendMessageTelegram(botToken string, chatID int64, text string) error {
	return SendMessageTelegramWithMarkup(botToken, chatID, text, nil)
}

func SendMessageTelegramWithMarkup(botToken string, chatID int64, text string, markup *InlineKeyboardMarkup) error {
	body := map[string]any{
		"chat_id":                  chatID,
		"text":                     text,
		"parse_mode":               "HTML",
		"disable_web_page_preview": true,
	}
	if markup != nil {
		body["reply_markup"] = markup
	}
	return callTelegram(context.Background(), botToken, "sendMessage", chatID, true, body)
}

// SendMessageTelegramWithLinkButton sends a message with a single inline
// "link" button (opens buttonURL when tapped) when buttonURL is non-empty,
// or a plain message otherwise. Used by the daily report to replace the
// old plain-text "Validator report: <url>" line with a tappable button.
func SendMessageTelegramWithLinkButton(botToken string, chatID int64, text, buttonText, buttonURL string) error {
	var markup *InlineKeyboardMarkup
	if buttonURL != "" {
		markup = &InlineKeyboardMarkup{
			InlineKeyboard: [][]InlineKeyboardButton{
				{{Text: buttonText, URL: buttonURL}},
			},
		}
	}
	return SendMessageTelegramWithMarkup(botToken, chatID, text, markup)
}

// EditMessageTelegramWithMarkup edits a message in place. Edits answer a
// user's tap, so they are not paced; a 429 is still retried.
func EditMessageTelegramWithMarkup(botToken string, chatID int64, messageID int, text string, markup *InlineKeyboardMarkup) error {
	body := map[string]any{
		"chat_id":                  chatID,
		"message_id":               messageID,
		"text":                     text,
		"parse_mode":               "HTML",
		"disable_web_page_preview": true,
	}
	if markup != nil {
		body["reply_markup"] = markup
	}
	return callTelegram(context.Background(), botToken, "editMessageText", chatID, false, body)
}

func AnswerCallbackQuery(botToken, callbackID string) error {
	body := map[string]any{
		"callback_query_id": callbackID,
	}
	return callTelegram(context.Background(), botToken, "answerCallbackQuery", 0, false, body)
}

// telegramResponse is the part of a Bot API answer the send path reads.
type telegramResponse struct {
	Ok          bool   `json:"ok"`
	Description string `json:"description"`
	Parameters  struct {
		RetryAfter int `json:"retry_after"`
	} `json:"parameters"`
}

// callTelegram posts body to the Bot API method and handles Telegram's
// limits. chatID is the target chat, or 0 when the call targets none.
//   - A chat known to have blocked the bot fails at once with ErrChatBlocked.
//   - paced calls wait for their slot in telegramPacer first.
//   - 429: holds every call of the bot for retry_after, including calls
//     already waiting for their slot, then retries (retry_after bounded by
//     telegramMaxRetryAfter, at most telegramMaxAttempts sends in all), else
//     ErrRateLimited.
//   - 403: marks the chat blocked (logged once) and returns ErrChatBlocked.
func callTelegram(ctx context.Context, botToken, method string, chatID int64, paced bool, body map[string]any) error {
	if chatID != 0 && isChatBlocked(botToken, chatID) {
		return fmt.Errorf("%w: chat_id=%d", ErrChatBlocked, chatID)
	}

	jsonBody, err := json.Marshal(body)
	if err != nil {
		return fmt.Errorf("marshal: %w", err)
	}
	apiURL := fmt.Sprintf("%s/bot%s/%s", telegramAPIBaseURL, botToken, method)

	for attempt := 1; ; attempt++ {
		if err := waitSendTurn(ctx, botToken, method, chatID, paced); err != nil {
			return err
		}

		status, res, err := postTelegram(ctx, apiURL, jsonBody)
		if err != nil {
			return err
		}

		switch {
		case status/100 == 2 && res.Ok:
			return nil
		case status == http.StatusForbidden && chatID != 0:
			markChatBlocked(botToken, chatID, res.Description)
			return fmt.Errorf("%w: chat_id=%d: %s", ErrChatBlocked, chatID, res.Description)
		case status == http.StatusTooManyRequests:
			wait := time.Duration(res.Parameters.RetryAfter) * time.Second
			if wait <= 0 {
				wait = time.Second
			}
			telegramPacer.backoff(botToken, telegramNow().Add(wait))
			if wait > telegramMaxQueueWait {
				log.Printf("⛔ telegram bot rate limited for %s: its sends fail until then", wait)
			}
			if attempt >= telegramMaxAttempts || wait > telegramMaxRetryAfter {
				return fmt.Errorf("%w: %s chat_id=%d retry_after=%s: %s", ErrRateLimited, method, chatID, wait, res.Description)
			}
			// The next attempt waits for the cooldown before sending.
			log.Printf("⏳ telegram %s rate limited (chat_id=%d), retrying in %s", method, chatID, wait)
		default:
			return fmt.Errorf("telegram http %d: %s", status, res.Description)
		}
	}
}

// waitSendTurn waits until the call may be sent: its paced slot when paced,
// then the end of the bot's 429 cooldown, re-checked after every wait since
// another call may extend it meanwhile. A paced call released by a cooldown
// books a fresh slot, so calls queued behind the same cooldown stay spaced
// instead of all sending at its end. Fails with ErrRateLimited when a wait
// would end after the call's queue deadline (telegramMaxQueueWait after it
// started waiting, however often the cooldown is extended), and with
// ErrChatBlocked when the chat was found blocked while waiting.
func waitSendTurn(ctx context.Context, botToken, method string, chatID int64, paced bool) error {
	pacer := telegramPacer
	deadline := pacer.queueDeadline(telegramNow())
	for {
		now := telegramNow()
		if paced {
			at, ok := pacer.reserve(now, botToken, chatID, deadline)
			if !ok {
				return fmt.Errorf("%w: %s chat_id=%d: send queue full, next slot in %s",
					ErrRateLimited, method, chatID, at.Sub(now).Round(time.Second))
			}
			if err := telegramSleep(ctx, at.Sub(now)); err != nil {
				return err
			}
			now = telegramNow()
		}
		until := pacer.cooldownUntil(botToken)
		if !until.After(now) {
			break
		}
		wait := until.Sub(now)
		if until.After(deadline) {
			return fmt.Errorf("%w: %s chat_id=%d: bot cooling down for %s",
				ErrRateLimited, method, chatID, wait.Round(time.Second))
		}
		if !paced {
			if err := telegramSleep(ctx, wait); err != nil {
				return err
			}
		}
		// A paced call's next reservation starts after the cooldown.
	}
	if chatID != 0 && isChatBlocked(botToken, chatID) {
		return fmt.Errorf("%w: chat_id=%d", ErrChatBlocked, chatID)
	}
	return nil
}

// withoutURL returns the cause of a *url.Error instead of the error itself,
// whose message quotes the request URL and so the bot token.
func withoutURL(err error) error {
	var uerr *url.Error
	if errors.As(err, &uerr) {
		return uerr.Err
	}
	return err
}

// postTelegram sends one request. A transport error is returned without its
// *url.Error wrapper, whose message carries the URL and so the bot token.
func postTelegram(ctx context.Context, apiURL string, jsonBody []byte) (int, telegramResponse, error) {
	var res telegramResponse
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, apiURL, bytes.NewReader(jsonBody))
	if err != nil {
		return 0, res, errors.New("build request: invalid Telegram API URL")
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := telegramHTTPClient.Do(req)
	if err != nil {
		return 0, res, fmt.Errorf("do request: %w", withoutURL(err))
	}
	defer resp.Body.Close()

	// always decode (even if 400) to retrieve Description
	_ = json.NewDecoder(resp.Body).Decode(&res)
	return resp.StatusCode, res, nil
}

// MsgTelegramAlert sends msg to every chat that has an active subscription for
// the given (chainID, addr) pair. chainID is used to scope the subscription
// lookup so that alerts from one chain do not bleed into chats that are
// monitoring a different chain.
// MsgTelegramChain sends msg to every chat of typeChatid that has at least one
// active subscription for chainID. Use this for chain-level alerts (stuck chain,
// activity restored, new validator) where no specific validator address is involved.
func MsgTelegramChain(msg, chainID, token, typeChatid string, db *gorm.DB) error {
	if token == "" {
		return fmt.Errorf("token is empty")
	}

	ids, err := database.GetChatIDsForChain(db, typeChatid, chainID)
	if err != nil {
		log.Printf("❌ GetChatIDsForChain failed (chain=%s): %v", chainID, err)
		return err
	}

	for _, chatID := range ids {
		if err := SendMessageTelegram(token, chatID, msg); errors.Is(err, ErrChatBlocked) {
			continue // logged once when the chat was found blocked
		} else if err != nil {
			log.Printf("❌ MsgTelegramChain send failed for chat_id=%d: %v", chatID, err)
		} else {
			log.Printf("✅ MsgTelegramChain sent to chat_id=%d (chain=%s)", chatID, chainID)
		}
	}
	return nil
}

// MsgTelegramGovdao sends a GovDAO notice about chainID to every GovDAO chat
// whose active chain is chainID, so a chat that picked another chain with
// /setchain does not receive this chain's proposals.
func MsgTelegramGovdao(msg, chainID, token, defaultChainID string, enabledChains []string, db *gorm.DB) error {
	if token == "" {
		return fmt.Errorf("token is empty")
	}

	prefs, err := database.GetAllGovdaoChatChains(db)
	if err != nil {
		log.Printf("❌ GetAllGovdaoChatChains failed: %v", err)
		return err
	}

	for _, chatID := range govdaoChatIDsForChain(prefs, chainID, defaultChainID, enabledChains) {
		if err := SendMessageTelegram(token, chatID, msg); errors.Is(err, ErrChatBlocked) {
			continue // logged once when the chat was found blocked
		} else if err != nil {
			log.Printf("❌ MsgTelegramGovdao send failed for chat_id=%d: %v", chatID, err)
		} else {
			log.Printf("✅ MsgTelegramGovdao sent to chat_id=%d (chain=%s)", chatID, chainID)
		}
	}
	return nil
}

// govdaoChatIDsForChain returns, in ascending order, the chats from prefs
// (chat_id -> stored chain) whose effective chain is chainID. A stored chain
// that is not enabled counts as defaultChainID: rows created before multi-chain
// support carry the migration default 'betanet', which may no longer be
// enabled, and those chats must keep receiving the default chain's notices.
func govdaoChatIDsForChain(prefs map[int64]string, chainID, defaultChainID string, enabledChains []string) []int64 {
	var ids []int64
	for chatID, stored := range prefs {
		effective := stored
		if !validateChainID(stored, enabledChains) {
			effective = defaultChainID
		}
		if effective == chainID {
			ids = append(ids, chatID)
		}
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return ids
}

func MsgTelegramAlert(msg string, addr, chainID, token, typeChatid string, db *gorm.DB) (err error) {

	if token == "" {
		return fmt.Errorf("token is empty")
	}

	ids, err := database.GetAllChatIDs(db, typeChatid)
	if err != nil {
		log.Printf("❌ GetAllChatIDs failed: %v", err)
		return err
	}

	for _, chatID := range ids {
		if isChatBlocked(token, chatID) {
			continue // logged once when the chat was found blocked
		}
		// check sub scoped to the chain that produced the alert
		subs, err := database.GetTelegramValidatorSub(db, chatID, chainID, true)
		if err != nil {
			log.Printf("⚠️  get subscriptions failed for chat_id=%d: %v", chatID, err)
			continue
		}
		// if empty not send
		if len(subs) == 0 {
			log.Printf("↪️  skip chat_id=%d (no active subscriptions)", chatID)
			continue
		}

		matched := false
		for _, s := range subs {
			if s.Addr == addr {
				matched = true
				if err := SendMessageTelegram(token, chatID, msg); errors.Is(err, ErrChatBlocked) {
					break // logged once when the chat was found blocked
				} else if err != nil {
					log.Printf("❌ send failed for chat_id=%d: %v", chatID, err)
				} else {
					log.Printf("✅ message sent to chat_id=%d (validator=%s)", chatID, addr)
				}
				break
			}
		}
		if !matched {
			log.Printf("↪️  skip chat_id=%d (no sub matching addr=%s on chain=%s)", chatID, addr, chainID)
		}

	}

	return nil
}

// ============================== handler telegram ==============================
// extractCommand returns the command at the start of msg and its arguments.
// A command addressed to another bot ("/status@OtherBot") is ignored, so the
// validator and GovDAO bots do not both answer in a shared group. botUsername
// is this bot's username without "@"; when it is empty (getMe failed) every
// addressed command is accepted.
func extractCommand(msg *message, botUsername string) (cmd, args string, ok bool) {
	if msg == nil || msg.Text == "" || len(msg.Entities) == 0 {
		return
	}
	for _, e := range msg.Entities {
		if e.Type == "bot_command" && e.Offset == 0 && e.Length <= len(msg.Text) {
			raw := msg.Text[:e.Length]           // ex: "/status@MyBot"
			parts := strings.SplitN(raw, "@", 2) // split off @MyBot
			if len(parts) == 2 && botUsername != "" && !strings.EqualFold(parts[1], botUsername) {
				return "", "", false
			}
			cmd = strings.ToLower(parts[0])               // "/status"
			args = strings.TrimSpace(msg.Text[e.Length:]) // get arguments
			return cmd, args, true
		}
	}
	return
}

// isAddressedCommand reports whether msg starts with a command carrying an
// "@botname" suffix.
func isAddressedCommand(msg *message) bool {
	if msg == nil {
		return false
	}
	for _, e := range msg.Entities {
		if e.Type == "bot_command" && e.Offset == 0 && e.Length <= len(msg.Text) {
			return strings.Contains(msg.Text[:e.Length], "@")
		}
	}
	return false
}

// fetchBotUsername returns the bot's username from the getMe endpoint.
func fetchBotUsername(token string) (string, error) {
	apiURL := telegramAPIBaseURL + "/bot" + url.PathEscape(token) + "/getMe"
	resp, err := telegramHTTPClient.Get(apiURL)
	if err != nil {
		return "", fmt.Errorf("do request: %w", withoutURL(err))
	}
	defer resp.Body.Close()

	var res struct {
		Ok          bool   `json:"ok"`
		Description string `json:"description"`
		Result      struct {
			Username string `json:"username"`
		} `json:"result"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&res); err != nil {
		return "", fmt.Errorf("decode: %w", err)
	}
	if resp.StatusCode/100 != 2 || !res.Ok {
		return "", fmt.Errorf("telegram http %d: %s", resp.StatusCode, res.Description)
	}
	return res.Result.Username, nil
}

// StartCommandLoop continuously reads getUpdates and calls the handlers.
// - token: ton bot token
// - stopCtx: to shut down properly (SIGINT/SIGTERM)

// allowedUpdatesParam lists the update types the loop reads. Telegram keeps
// the last allowed_updates a bot asked for, so it is always sent: without
// it, a list set earlier without my_chat_member would silently drop the
// membership updates that lift a chat's block.
var allowedUpdatesParam = url.QueryEscape(`["message","channel_post","callback_query","my_chat_member"]`)

// StartCommandLoop continuously reads getUpdates and calls the handlers.
// chainID is used when creating the hour-report row for a new validator chat.
// Pass an empty string for bots that do not need chain-scoped hour reports
// (e.g. govdao).
func StartCommandLoop(stopCtx context.Context, token string, handlers map[string]func(int64, string), callbackHandler func(int64, int, string), typeChatid string, db *gorm.DB, chainID ...string) error {
	base := telegramAPIBaseURL + "/bot" + url.PathEscape(token) + "/getUpdates"
	offset := 0
	httpClient := &http.Client{Timeout: 50 * time.Second}

	// Resolve the default chain for InsertChatID.
	defaultChain := ""
	if len(chainID) > 0 {
		defaultChain = chainID[0]
	}

	// The bot username lets extractCommand ignore commands addressed to
	// another bot. A failed lookup is retried on the next addressed command.
	botUsername, err := fetchBotUsername(token)
	if err != nil {
		log.Printf("⚠️ StartCommandLoop(%s): getMe failed, commands addressed to other bots are accepted until it succeeds: %v", typeChatid, err)
	}

	// Hydrate chatChainState from DB for validator bots on startup.
	if typeChatid == "validator" {
		prefs, err := database.GetAllChatChains(db)
		if err != nil {
			log.Printf("⚠️ StartCommandLoop: failed to hydrate chatChainState: %v", err)
		} else {
			for chatID, cid := range prefs {
				setActiveChain(chatID, cid)
			}
			log.Printf("ℹ️ Hydrated chain preferences for %d validator chats", len(prefs))
		}
	}

	// Hydrate govdaoChatChainState from DB for govdao bots on startup.
	if typeChatid == "govdao" {
		prefs, err := database.GetAllGovdaoChatChains(db)
		if err != nil {
			log.Printf("⚠️ StartCommandLoop: failed to hydrate govdao chatChainState: %v", err)
		} else {
			for chatID, cid := range prefs {
				setGovdaoActiveChain(chatID, cid)
			}
			log.Printf("ℹ️ Hydrated chain preferences for %d govdao chats", len(prefs))
		}
	}

	for {
		select {
		case <-stopCtx.Done():
			return nil
		default:
		}

		url := base + "?timeout=30&allowed_updates=" + allowedUpdatesParam
		if offset > 0 {
			url += fmt.Sprintf("&offset=%d", offset)
		}

		resp, err := httpClient.Get(url)
		if err != nil {
			time.Sleep(2 * time.Second) // small network backoff
			continue
		}
		var payload updatesResp
		if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
			resp.Body.Close()
			time.Sleep(1 * time.Second)
			continue
		}
		resp.Body.Close()
		if !payload.Ok {
			time.Sleep(2 * time.Second)
			continue
		}

		for _, up := range payload.Result {
			if up.UpdateID >= offset {
				offset = up.UpdateID + 1
			}
			if up.MyChatMember != nil {
				trackBotMembership(token, up.MyChatMember)
				continue
			}
			if up.CallbackQuery != nil {
				if up.CallbackQuery.Message == nil || up.CallbackQuery.Message.Chat.ID == 0 {
					continue
				}
				unblockChat(token, up.CallbackQuery.Message.Chat.ID)
				// Not inline: a 429 retry would stall the update loop.
				go func(id string) { _ = AnswerCallbackQuery(token, id) }(up.CallbackQuery.ID)
				if callbackHandler != nil {
					go callbackHandler(
						up.CallbackQuery.Message.Chat.ID,
						up.CallbackQuery.Message.MessageID,
						up.CallbackQuery.Data,
					)
				}
				continue
			}
			if up.Message == nil || up.Message.Chat.ID == 0 {
				continue
			}
			unblockChat(token, up.Message.Chat.ID)
			// Register the chat (idempotent upsert) before dispatching its
			// command. Registering in a goroutine raced a first /setchain:
			// its UPDATE could run before the INSERT, match no row, and leave
			// the chat stored on the default chain, which the chain-scoped
			// broadcasts read.
			chatIDToInsert := up.Message.Chat.ID
			insert, err := database.InsertChatID(db, chatIDToInsert, typeChatid, defaultChain)
			if err != nil {
				log.Printf("⚠️ InsertChatID failed for chat_id=%d: %v", chatIDToInsert, err)
			}
			go func() {
				if insert && typeChatid == "govdao" && defaultChain != "" {
					// A new chat starts on the default chain: send it that
					// chain's latest proposal, not the latest one of any chain.
					last, err := database.GetLastGovDaoInfoByChain(db, defaultChain)
					if err != nil {
						log.Printf("error get last govdao proposal (chain=%s): %s", defaultChain, err)
						return
					}
					if last.ChainID == "" {
						return // no proposal recorded on this chain yet
					}
					if err := SendReportGovdaoTelegram(last.ChainID, last.Id, last.Title, last.Url, last.Tx, token, chatIDToInsert); err != nil {
						log.Printf("❌ SendReportGovdaoTelegram failed for chat_id=%d: %v", chatIDToInsert, err)
					}
				}
			}()
			if HandleSearchInput(token, db, typeChatid, up.Message.Chat.ID, up.Message.Text) {
				continue
			}
			// ========================
			if botUsername == "" && isAddressedCommand(up.Message) {
				if name, err := fetchBotUsername(token); err == nil {
					botUsername = name
				}
			}
			cmd, args, ok := extractCommand(up.Message, botUsername)
			if !ok {
				continue
			}
			if h, found := handlers[cmd]; found {
				go h(up.Message.Chat.ID, args) // async to not to block
			} else if h, found := handlers["*"]; found {
				go h(up.Message.Chat.ID, cmd+" "+args)
			}
		}
	}
}

// trackBotMembership keeps the blocked-chat set in step with the bot's own
// membership: a chat that blocks or removes the bot is skipped at once, one
// that unblocks or re-adds it is reachable again.
func trackBotMembership(token string, upd *chatMemberUpd) {
	if upd.Chat.ID == 0 {
		return
	}
	switch upd.NewChatMember.Status {
	case "member", "administrator", "creator":
		unblockChat(token, upd.Chat.ID)
	case "kicked", "left":
		markChatBlocked(token, upd.Chat.ID, "bot "+upd.NewChatMember.Status)
	}
}

func parseParams(args string) map[string]string {
	out := map[string]string{}
	for _, tok := range strings.Fields(args) { // split by spaces

		tok = strings.TrimPrefix(tok, "--")
		kv := strings.SplitN(tok, "=", 2)
		if len(kv) == 2 {
			k := strings.ToLower(strings.TrimSpace(kv[0]))
			v := strings.Trim(kv[1], `"'`)
			out[k] = v
		}
	}
	return out
}
