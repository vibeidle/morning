package content

// Language selects the renderer's fixed labels, independently of source text.
type Language string

const (
	// English is the default label language.
	English Language = "en"
	// Chinese restores the renderer's Chinese labels.
	Chinese Language = "zh"
)

type labels struct {
	text, image, video, voice, file, sticker string
	link, location, contact, forward         string
	mixed, system, recall, message           string
	quote, transcript, cover, coverOnly      string
	unavailable, chatHistory, omittedRecords string
	id                                       string
}

var labelTables = map[Language]*labels{
	English: {
		text: "Text", image: "Image", video: "Video", voice: "Voice", file: "File", sticker: "Sticker",
		link: "Link", location: "Location", contact: "Contact", forward: "Forward",
		mixed: "Mixed", system: "System message", recall: "Recalled message", message: "Message",
		quote: "Quote", transcript: "Transcript: ", cover: "Cover", coverOnly: "cover only",
		unavailable: "unavailable", chatHistory: "Chat history", omittedRecords: "… (%d records omitted)",
		id: "ID: ",
	},
	Chinese: {
		text: "文本", image: "图片", video: "视频", voice: "语音", file: "文件", sticker: "动画表情",
		link: "链接", location: "位置", contact: "名片", forward: "合并转发",
		mixed: "图文", system: "系统消息", recall: "撤回消息", message: "消息",
		quote: "引用", transcript: "转写：", cover: "封面", coverOnly: "仅封面",
		unavailable: "获取失败", chatHistory: "聊天记录", omittedRecords: "…（省略 %d 条记录）",
		id: "ID: ",
	},
}
