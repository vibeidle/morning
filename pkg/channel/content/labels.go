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
	poll, notice, announcement               string
	voiceCall, videoCall                     string
	callCompleted, callMissed, callDeclined  string
	callCanceled, callBusy, callOngoing      string
	redPacket, transfer, paymentRequest      string
	refund, payment                          string
	eventJoined, eventInvited, eventLeft     string
	eventRemoved, eventTitleChanged          string
	eventPhotoChanged, eventPhotoRemoved     string
	eventMessagePinned, eventAnnouncement    string
	eventGroupCreated, eventCallStarted      string
	eventCallEnded, eventTTLChanged          string
	eventTTLDisabled                         string
	listSep                                  string
}

var labelTables = map[Language]*labels{
	English: {
		text: "Text", image: "Image", video: "Video", voice: "Voice", file: "File", sticker: "Sticker",
		link: "Link", location: "Location", contact: "Contact", forward: "Forward",
		mixed: "Mixed", system: "System message", recall: "Recalled message", message: "Message",
		quote: "Quote", transcript: "Transcript: ", cover: "Cover", coverOnly: "cover only",
		unavailable: "unavailable", chatHistory: "Chat history", omittedRecords: "… (%d records omitted)",
		id:   "ID: ",
		poll: "Poll", notice: "Notice", announcement: "Announcement",
		voiceCall: "Voice call", videoCall: "Video call",
		callCompleted: "completed", callMissed: "missed", callDeclined: "declined",
		callCanceled: "canceled", callBusy: "busy", callOngoing: "ongoing",
		redPacket: "Red packet", transfer: "Transfer", paymentRequest: "Payment request",
		refund: "Refund", payment: "Payment",
		eventJoined: "joined the group", eventInvited: "invited %s to the group", eventLeft: "left the group",
		eventRemoved: "removed %s from the group", eventTitleChanged: "changed the group name to %q",
		eventPhotoChanged: "updated the group photo", eventPhotoRemoved: "removed the group photo",
		eventMessagePinned: "pinned a message", eventAnnouncement: "updated the group announcement",
		eventGroupCreated: "created the group %q", eventCallStarted: "started a call",
		eventCallEnded: "Call ended", eventTTLChanged: "set auto-delete to %s",
		eventTTLDisabled: "disabled auto-delete",
		listSep:          ", ",
	},
	Chinese: {
		text: "文本", image: "图片", video: "视频", voice: "语音", file: "文件", sticker: "动画表情",
		link: "链接", location: "位置", contact: "名片", forward: "合并转发",
		mixed: "图文", system: "系统消息", recall: "撤回消息", message: "消息",
		quote: "引用", transcript: "转写：", cover: "封面", coverOnly: "仅封面",
		unavailable: "获取失败", chatHistory: "聊天记录", omittedRecords: "…（省略 %d 条记录）",
		id:   "ID: ",
		poll: "投票", notice: "通知", announcement: "群公告",
		voiceCall: "语音通话", videoCall: "视频通话",
		callCompleted: "已结束", callMissed: "未接听", callDeclined: "已拒绝",
		callCanceled: "已取消", callBusy: "对方忙", callOngoing: "通话中",
		redPacket: "红包", transfer: "转账", paymentRequest: "收款",
		refund: "退款", payment: "付款",
		eventJoined: "加入了群聊", eventInvited: "邀请了 %s 加入群聊", eventLeft: "退出了群聊",
		eventRemoved: "将 %s 移出了群聊", eventTitleChanged: "将群名称修改为「%s」",
		eventPhotoChanged: "更换了群头像", eventPhotoRemoved: "移除了群头像",
		eventMessagePinned: "置顶了一条消息", eventAnnouncement: "更新了群公告",
		eventGroupCreated: "创建了群聊「%s」", eventCallStarted: "发起了通话",
		eventCallEnded: "通话已结束", eventTTLChanged: "设置了消息自动删除（%s）",
		eventTTLDisabled: "关闭了消息自动删除",
		listSep:          "、",
	},
}
