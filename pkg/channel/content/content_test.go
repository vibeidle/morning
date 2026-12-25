package content_test

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"flag"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/vibeidle/morning/pkg/channel/content"
	"github.com/vibeidle/morning/pkg/channel/model"
)

var updateRenderFixture = flag.Bool("update-render-fixture", false, "regenerate testdata/render.json from the renderer golden cases")

// TestRenderGolden provides executable rendering examples: structured fields in, standard text out.
// Both label languages use the same source inputs; source text stays unchanged.
func TestRenderGolden(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		message model.Message
		payload *content.Payload
		want    string
		chinese string
	}{
		{
			name:    "ordinary link uses the default label",
			message: model.Message{Type: model.MessageTypeLink},
			payload: &content.Payload{Link: &content.Link{URL: "https://example.com/", Title: "Title"}},
			want:    "[Link|Title](https://example.com/)",
			chinese: "[链接|Title](https://example.com/)",
		},
		{
			name:    "unnamed sticker uses the default label",
			message: model.Message{Type: model.MessageTypeSticker, Media: []model.Media{{URL: "media://file_0000000000e00800000000000k", Type: model.MediaTypeSticker}}},
			want:    "![Sticker](media://file_0000000000e00800000000000k)",
			chinese: "![动画表情](media://file_0000000000e00800000000000k)",
		},
		{
			name:    "video item without a URL is cover only",
			message: model.Message{Type: model.MessageTypeVideo, Media: []model.Media{{Type: model.MediaTypeVideo}}},
			want:    "[Video|cover only]",
			chinese: "[视频|仅封面]",
		},
		{
			name:    "source label remains unchanged",
			message: model.Message{Type: model.MessageTypeLink},
			payload: &content.Payload{Link: &content.Link{Title: "Title", Source: "来源"}},
			want:    "[来源|Title]",
			chinese: "[来源|Title]",
		},
		{
			name:    "text keeps the source body",
			message: model.Message{Type: model.MessageTypeText, Content: "下午三点\n会议室 B2"},
			want:    "下午三点\n会议室 B2",
			chinese: "下午三点\n会议室 B2",
		},
		{
			name:    "text with a quoted message",
			message: model.Message{Type: model.MessageTypeText, Content: "回复一下"},
			payload: &content.Payload{Quote: &content.Quote{MessageID: "m_101", SenderID: "bob", SenderName: "Bob", Time: "2026-09-24T19:35:00+08:00", Type: model.MessageTypeText, Content: "123"}},
			want:    "> [Quote|Bob 2026-09-24T19:35:00+08:00]\n> 123\n\n回复一下",
			chinese: "> [引用|Bob 2026-09-24T19:35:00+08:00]\n> 123\n\n回复一下",
		},
		{
			name:    "quote with name only",
			message: model.Message{Type: model.MessageTypeText, Content: "Reply"},
			payload: &content.Payload{Quote: &content.Quote{SenderName: "Bob", Type: model.MessageTypeText, Content: "123"}},
			want:    "> [Quote|Bob]\n> 123\n\nReply",
			chinese: "> [引用|Bob]\n> 123\n\nReply",
		},
		{
			name:    "quote with time only",
			message: model.Message{Type: model.MessageTypeText, Content: "Reply"},
			payload: &content.Payload{Quote: &content.Quote{Time: "2026-10-08T08:25:44Z", Type: model.MessageTypeText, Content: "123"}},
			want:    "> [Quote|2026-10-08T08:25:44Z]\n> 123\n\nReply",
			chinese: "> [引用|2026-10-08T08:25:44Z]\n> 123\n\nReply",
		},
		{
			name:    "quote with sender ID only",
			message: model.Message{Type: model.MessageTypeText, Content: "Reply"},
			payload: &content.Payload{Quote: &content.Quote{SenderID: "contact_bob", Type: model.MessageTypeText, Content: "123"}},
			want:    "> [Quote|Quote]\n> 123\n\nReply",
			chinese: "> [引用|引用]\n> 123\n\nReply",
		},
		{
			name:    "quote with sender ID and time",
			message: model.Message{Type: model.MessageTypeText, Content: "Reply"},
			payload: &content.Payload{Quote: &content.Quote{SenderID: "contact_bob", Time: "2026-10-08T08:25:44Z", Type: model.MessageTypeText, Content: "123"}},
			want:    "> [Quote|2026-10-08T08:25:44Z]\n> 123\n\nReply",
			chinese: "> [引用|2026-10-08T08:25:44Z]\n> 123\n\nReply",
		},
		{
			name:    "quote without attribution",
			message: model.Message{Type: model.MessageTypeText, Content: "Reply"},
			payload: &content.Payload{Quote: &content.Quote{Type: model.MessageTypeText, Content: "123"}},
			want:    "> [Quote|Quote]\n> 123\n\nReply",
			chinese: "> [引用|引用]\n> 123\n\nReply",
		},
		{
			name:    "quote with empty content",
			message: model.Message{Type: model.MessageTypeText, Content: "Reply"},
			payload: &content.Payload{Quote: &content.Quote{SenderName: "Bob", Type: model.MessageTypeVoice}},
			want:    "> [Quote|Bob]\n> [Voice]\n\nReply",
			chinese: "> [引用|Bob]\n> [语音]\n\nReply",
		},
		{
			name:    "quote with escaped name",
			message: model.Message{Type: model.MessageTypeText, Content: "Reply"},
			payload: &content.Payload{Quote: &content.Quote{SenderName: "Bob [Support] \\\r\nDesk", Type: model.MessageTypeVoice}},
			want:    "> [Quote|Bob \\[Support\\] \\\\ Desk]\n> [Voice]\n\nReply",
			chinese: "> [引用|Bob \\[Support\\] \\\\ Desk]\n> [语音]\n\nReply",
		},
		{
			name:    "image quote with a text reply",
			message: model.Message{Type: model.MessageTypeText, Content: "这么便宜"},
			payload: &content.Payload{Quote: &content.Quote{SenderName: "lx", Time: "2026-10-08T08:25:44Z", Type: model.MessageTypeImage, Content: "![Image](media://file_0000000000e008000000000003)"}},
			want:    "> [Quote|lx 2026-10-08T08:25:44Z]\n> ![Image](media://file_0000000000e008000000000003)\n\n这么便宜",
			chinese: "> [引用|lx 2026-10-08T08:25:44Z]\n> ![Image](media://file_0000000000e008000000000003)\n\n这么便宜",
		},
		{
			name: "image quote with an image reply",
			message: model.Message{Type: model.MessageTypeImage, Media: []model.Media{
				{URL: "media://file_0000000000e008000000000003", Type: model.MediaTypeImage, Name: "quoted"},
				{URL: "media://file_0000000000e008000000000004", Type: model.MediaTypeImage, Name: "reply"},
			}},
			payload: &content.Payload{Quote: &content.Quote{SenderName: "Bob", Type: model.MessageTypeImage, Content: "![Image](media://file_0000000000e008000000000003)"}},
			want:    "> [Quote|Bob]\n> ![Image](media://file_0000000000e008000000000003)\n\n![quoted](media://file_0000000000e008000000000003)\n![reply](media://file_0000000000e008000000000004)",
			chinese: "> [引用|Bob]\n> ![Image](media://file_0000000000e008000000000003)\n\n![quoted](media://file_0000000000e008000000000003)\n![reply](media://file_0000000000e008000000000004)",
		},
		{
			name:    "inline video with a file ID",
			message: model.Message{Type: model.MessageTypeVideo, Media: []model.Media{{URL: "media://file_0000000000e008000000000004", Type: model.MediaTypeVideo}}},
			want:    "![Video](media://file_0000000000e008000000000004)",
			chinese: "![视频](media://file_0000000000e008000000000004)",
		},
		{
			name:    "inline voice with a file ID",
			message: model.Message{Type: model.MessageTypeVoice, Media: []model.Media{{URL: "media://file_0000000000e008000000000004", Type: model.MediaTypeVoice}}},
			want:    "![Voice](media://file_0000000000e008000000000004)",
			chinese: "![语音](media://file_0000000000e008000000000004)",
		},
		{
			name:    "inline sticker with a file ID",
			message: model.Message{Type: model.MessageTypeSticker, Media: []model.Media{{URL: "media://file_0000000000e008000000000004", Type: model.MediaTypeSticker}}},
			want:    "![Sticker](media://file_0000000000e008000000000004)",
			chinese: "![动画表情](media://file_0000000000e008000000000004)",
		},
		{
			name:    "quote with name and time but no content",
			message: model.Message{Type: model.MessageTypeText, Content: "Reply"},
			payload: &content.Payload{Quote: &content.Quote{SenderName: "Bob", Time: "2026-10-08T08:25:44Z", Type: model.MessageTypeVoice}},
			want:    "> [Quote|Bob 2026-10-08T08:25:44Z]\n> [Voice]\n\nReply",
			chinese: "> [引用|Bob 2026-10-08T08:25:44Z]\n> [语音]\n\nReply",
		},
		{
			name: "mixed inline media with file IDs",
			message: model.Message{Type: model.MessageTypeMixed, Media: []model.Media{
				{URL: "media://file_0000000000e008000000000004", Type: model.MediaTypeVideo},
				{URL: "media://file_0000000000e008000000000009", Type: model.MediaTypeVoice},
				{URL: "media://file_0000000000e008000000000010", Type: model.MediaTypeSticker},
			}},
			want:    "![Video](media://file_0000000000e008000000000004)\n![Voice](media://file_0000000000e008000000000009)\n![Sticker](media://file_0000000000e008000000000010)",
			chinese: "![视频](media://file_0000000000e008000000000004)\n![语音](media://file_0000000000e008000000000009)\n![动画表情](media://file_0000000000e008000000000010)",
		},
		{
			name:    "quote before a source status block",
			message: model.Message{Type: model.MessageTypeText, Content: "> [Ticket|Support]\n> [Pending]\n\nReply"},
			payload: &content.Payload{Quote: &content.Quote{SenderName: "Bob", Type: model.MessageTypeVoice}},
			want:    "> [Quote|Bob]\n> [Voice]\n\n> [Ticket|Support]\n> [Pending]\n\nReply",
			chinese: "> [引用|Bob]\n> [语音]\n\n> [Ticket|Support]\n> [Pending]\n\nReply",
		},
		{
			name:    "image replying to a quote puts the quote first",
			message: model.Message{Type: model.MessageTypeImage, Media: []model.Media{{URL: "media://file_0000000000e00800000000000a", Type: model.MediaTypeImage, Name: "photo.jpg"}}},
			payload: &content.Payload{Quote: &content.Quote{SenderName: "lx", Type: model.MessageTypeImage, Content: "![Image](media://file_0000000000e008000000000009)"}},
			want:    "> [Quote|lx]\n> ![Image](media://file_0000000000e008000000000009)\n\n![photo.jpg](media://file_0000000000e00800000000000a)",
			chinese: "> [引用|lx]\n> ![Image](media://file_0000000000e008000000000009)\n\n![photo.jpg](media://file_0000000000e00800000000000a)",
		},
		{
			name:    "a reply with no body keeps only the quote",
			message: model.Message{Type: model.MessageTypeText},
			payload: &content.Payload{Quote: &content.Quote{SenderName: "Bob", Type: model.MessageTypeVoice}},
			want:    "> [Quote|Bob]\n> [Voice]",
			chinese: "> [引用|Bob]\n> [语音]",
		},
		{
			name:    "image without a caption",
			message: model.Message{Type: model.MessageTypeImage, Media: []model.Media{{URL: "media://file_0000000000e00800000000000a", Type: model.MediaTypeImage, Name: "photo.jpg", MIMEType: "image/jpeg", Size: 92559, Width: 800, Height: 600}}},
			want:    "![photo.jpg](media://file_0000000000e00800000000000a)",
			chinese: "![photo.jpg](media://file_0000000000e00800000000000a)",
		},
		{
			name:    "image reference repeated in content is not duplicated",
			message: model.Message{Type: model.MessageTypeImage, Content: "![Image](media://file_0000000000e00800000000000a)", Media: []model.Media{{URL: "media://file_0000000000e00800000000000a", Type: model.MediaTypeImage, Name: "photo.jpg"}}},
			want:    "![photo.jpg](media://file_0000000000e00800000000000a)",
			chinese: "![photo.jpg](media://file_0000000000e00800000000000a)",
		},
		{
			name:    "video carries its duration",
			message: model.Message{Type: model.MessageTypeVideo, Media: []model.Media{{URL: "media://file_0000000000e00800000000000n", Type: model.MediaTypeVideo, Name: "clip.mp4", DurationMilliseconds: 90000, Width: 1920, Height: 1080}}},
			want:    "![Video 1:30](media://file_0000000000e00800000000000n)",
			chinese: "![视频 1:30](media://file_0000000000e00800000000000n)",
		},
		{
			name:    "video with only a poster says so",
			message: model.Message{Type: model.MessageTypeVideo, Media: []model.Media{{URL: "media://file_0000000000e00800000000000g", Type: model.MediaTypeImage, Name: "poster.jpg"}}},
			want:    "![poster.jpg](media://file_0000000000e00800000000000g)",
			chinese: "![poster.jpg](media://file_0000000000e00800000000000g)",
		},
		{
			name:    "voice carries its duration and transcript",
			message: model.Message{Type: model.MessageTypeVoice, Media: []model.Media{{URL: "media://file_0000000000e00800000000000m", Type: model.MediaTypeVoice, MIMEType: "audio/wav", DurationMilliseconds: 3200}}},
			payload: &content.Payload{Transcript: "测试测试。"},
			want:    "![Voice 0:03](media://file_0000000000e00800000000000m)\nTranscript: 测试测试。",
			chinese: "![语音 0:03](media://file_0000000000e00800000000000m)\n转写：测试测试。",
		},
		{
			name:    "file shows its size",
			message: model.Message{Type: model.MessageTypeFile, Media: []model.Media{{URL: "media://file_0000000000e008000000000003", Type: model.MediaTypeFile, Name: "报告.pdf", Size: 204800}}},
			want:    "[File|报告.pdf 200.0 KB](media://file_0000000000e008000000000003)",
			chinese: "[文件|报告.pdf 200.0 KB](media://file_0000000000e008000000000003)",
		},
		{
			name:    "unreadable file keeps its name",
			message: model.Message{Type: model.MessageTypeFile, Media: []model.Media{{Type: model.MediaTypeFile, Name: "报告.pdf"}}},
			want:    "[File|报告.pdf unavailable]",
			chinese: "[文件|报告.pdf 获取失败]",
		},
		{
			name:    "sticker without bytes falls back to its label",
			message: model.Message{Type: model.MessageTypeSticker, Content: "[Sticker]"},
			want:    "[Sticker]",
			chinese: "[Sticker]",
		},
		{
			name:    "sticker given as a third-party URL keeps the caption",
			message: model.Message{Type: model.MessageTypeSticker, Content: "![Sticker](https://cdn.example.com/s.gif)"},
			want:    "![Sticker](https://cdn.example.com/s.gif)",
			chinese: "![Sticker](https://cdn.example.com/s.gif)",
		},
		{
			name:    "a multiline caption holding its own reference is kept",
			message: model.Message{Type: model.MessageTypeImage, Content: "今天的天气\n![另一张](media://file_0000000000e008000000000008)", Media: []model.Media{{URL: "media://file_0000000000e008000000000007", Type: model.MediaTypeImage, Name: "photo.jpg"}}},
			want:    "![photo.jpg](media://file_0000000000e008000000000007)\n今天的天气\n![另一张](media://file_0000000000e008000000000008)",
			chinese: "![photo.jpg](media://file_0000000000e008000000000007)\n今天的天气\n![另一张](media://file_0000000000e008000000000008)",
		},
		{
			name:    "image caption is kept beside the media reference",
			message: model.Message{Type: model.MessageTypeImage, Content: "今天的天气", Media: []model.Media{{URL: "media://file_0000000000e008000000000007", Type: model.MediaTypeImage, Name: "photo.jpg"}}},
			want:    "![photo.jpg](media://file_0000000000e008000000000007)\n今天的天气",
			chinese: "![photo.jpg](media://file_0000000000e008000000000007)\n今天的天气",
		},
		{
			name:    "link card",
			message: model.Message{Type: model.MessageTypeLink},
			payload: &content.Payload{Link: &content.Link{URL: "https://example.com/a", Title: "新版本上线", Description: "从知识管理到团队协作", Source: "Article"}},
			want:    "[Article|新版本上线](https://example.com/a)\n从知识管理到团队协作",
			chinese: "[Article|新版本上线](https://example.com/a)\n从知识管理到团队协作",
		},
		{
			name:    "application item keeps its source label",
			message: model.Message{Type: model.MessageTypeLink},
			payload: &content.Payload{Link: &content.Link{URL: "https://app.example.com/x", Title: "来一杯咖啡", Source: "App"}},
			want:    "[App|来一杯咖啡](https://app.example.com/x)",
			chinese: "[App|来一杯咖啡](https://app.example.com/x)",
		},
		{
			name:    "shared card without a URL keeps its title and cover",
			message: model.Message{Type: model.MessageTypeLink, Media: []model.Media{{URL: "media://file_0000000000e008000000000002", Type: model.MediaTypeImage, Name: "封面"}}},
			payload: &content.Payload{Link: &content.Link{Title: "一段视频", Description: "某频道", Source: "Feed", Thumbnail: "media://file_0000000000e008000000000002"}},
			want:    "[Feed|一段视频]\n某频道\n![Cover](media://file_0000000000e008000000000002)",
			chinese: "[Feed|一段视频]\n某频道\n![封面](media://file_0000000000e008000000000002)",
		},
		{
			name:    "link without structured fields uses the source body",
			message: model.Message{Type: model.MessageTypeLink, Content: "[Link|标题](https://example.com/)"},
			want:    "[Link|标题](https://example.com/)",
			chinese: "[Link|标题](https://example.com/)",
		},
		{
			name:    "location carries coordinates for the agent",
			message: model.Message{Type: model.MessageTypeLocation},
			payload: &content.Payload{Location: &content.Location{Latitude: 31.239, Longitude: 121.49971, Name: "陆家嘴", Address: "上海市浦东新区"}},
			want:    "[Location|陆家嘴, 上海市浦东新区] 31.239000,121.499710",
			chinese: "[位置|陆家嘴, 上海市浦东新区] 31.239000,121.499710",
		},
		{
			name:    "location name only",
			message: model.Message{Type: model.MessageTypeLocation},
			payload: &content.Payload{Location: &content.Location{Name: "某市中心广场", Latitude: 31.2304, Longitude: 121.4737}},
			want:    "[Location|某市中心广场] 31.230400,121.473700",
			chinese: "[位置|某市中心广场] 31.230400,121.473700",
		},
		{
			name:    "contact card names the person",
			message: model.Message{Type: model.MessageTypeContact},
			payload: &content.Payload{Contact: &content.Contact{ContactID: "contact_alice", Name: "Alice"}},
			want:    "[Contact|Alice] ID: contact_alice",
			chinese: "[名片|Alice] ID: contact_alice",
		},
		{
			name: "forwarded record indents entries",
			message: model.Message{Type: model.MessageTypeForward, Submessages: []model.Submessage{
				{SenderName: "甲", Time: time.Date(2026, 9, 24, 18, 35, 0, 0, time.UTC), Type: model.MessageTypeText, Content: "欢迎"},
				{SenderName: "乙", Time: time.Date(2026, 9, 24, 19, 11, 0, 0, time.UTC), Type: model.MessageTypeImage, Media: []model.Media{{URL: "media://file_0000000000e008000000000006", Type: model.MediaTypeImage, Name: "照片.jpg"}}},
			}},
			payload: &content.Payload{Forward: &content.Forward{Title: "群聊的聊天记录"}},
			want:    "[Forward|群聊的聊天记录]\n  甲 2026-09-24T18:35:00Z\n  欢迎\n  乙 2026-09-24T19:11:00Z\n  ![照片.jpg](media://file_0000000000e008000000000006)",
			chinese: "[合并转发|群聊的聊天记录]\n  甲 2026-09-24T18:35:00Z\n  欢迎\n  乙 2026-09-24T19:11:00Z\n  ![照片.jpg](media://file_0000000000e008000000000006)",
		},
		{
			name:    "media type without attachments keeps the source reference",
			message: model.Message{Type: model.MessageTypeFile, Content: "[File|接口文档.md](media://file_0000000000e00800000000000e)"},
			want:    "[File|接口文档.md](media://file_0000000000e00800000000000e)",
			chinese: "[File|接口文档.md](media://file_0000000000e00800000000000e)",
		},
		{
			name:    "voice keeps the source transcript when no structured field is given",
			message: model.Message{Type: model.MessageTypeVoice, Media: []model.Media{{URL: "media://file_0000000000e00800000000000f", Type: model.MediaTypeVoice, Name: "a.wav"}}},
			want:    "![Voice](media://file_0000000000e00800000000000f)",
			chinese: "![语音](media://file_0000000000e00800000000000f)",
		},
		{
			name:    "forwarded record without structured fields keeps the source text",
			message: model.Message{Type: model.MessageTypeForward, Content: "[Forward|记录]\n  甲 2026-09-24 18:35\n  欢迎"},
			want:    "[Forward|记录]\n  甲 2026-09-24 18:35\n  欢迎",
			chinese: "[Forward|记录]\n  甲 2026-09-24 18:35\n  欢迎",
		},
		{
			name:    "forwarded record and a quote are written differently",
			message: model.Message{Type: model.MessageTypeForward, Content: "看这个", Submessages: []model.Submessage{{SenderName: "甲", Type: model.MessageTypeText, Content: "欢迎"}}},
			payload: &content.Payload{
				Quote:   &content.Quote{SenderName: "Bob", Type: model.MessageTypeText, Content: "123"},
				Forward: &content.Forward{Title: "记录"},
			},
			want:    "[Forward|记录]\n  甲\n  欢迎",
			chinese: "[合并转发|记录]\n  甲\n  欢迎",
		},
		{
			name:    "forward without payload keeps its records",
			message: model.Message{Type: model.MessageTypeForward, Submessages: []model.Submessage{{SenderName: "甲", Type: model.MessageTypeText, Content: "欢迎"}}},
			want:    "[Forward|Chat history]\n  甲\n  欢迎",
			chinese: "[合并转发|聊天记录]\n  甲\n  欢迎",
		},
		{
			name: "nested forward without payload keeps its records",
			message: model.Message{Type: model.MessageTypeForward, Submessages: []model.Submessage{
				{Type: model.MessageTypeForward, Submessages: []model.Submessage{{SenderName: "乙", Type: model.MessageTypeText, Content: "收到"}}},
			}},
			want:    "[Forward|Chat history]\n  [Forward|Chat history]\n    乙\n    收到",
			chinese: "[合并转发|聊天记录]\n  [合并转发|聊天记录]\n    乙\n    收到",
		},
		{
			name: "nested forward deepens the indent by one level",
			message: model.Message{Type: model.MessageTypeForward, Submessages: []model.Submessage{
				{SenderName: "甲", Type: model.MessageTypeText, Content: "看看"},
				{Type: model.MessageTypeForward, Payload: jsontext.Value(`{"forward":{"title":"内层"}}`), Submessages: []model.Submessage{{SenderName: "乙", Type: model.MessageTypeText, Content: "收到"}}},
			}},
			payload: &content.Payload{Forward: &content.Forward{Title: "外层"}},
			want:    "[Forward|外层]\n  甲\n  看看\n  [Forward|内层]\n    乙\n    收到",
			chinese: "[合并转发|外层]\n  甲\n  看看\n  [合并转发|内层]\n    乙\n    收到",
		},
		{
			name:    "a bracket in a file name does not close the link",
			message: model.Message{Type: model.MessageTypeFile, Media: []model.Media{{URL: "media://file_0000000000e008000000000003", Type: model.MediaTypeFile, Name: "report]final.pdf"}}},
			want:    `[File|report\]final.pdf](media://file_0000000000e008000000000003)`,
			chinese: "[文件|report\\]final.pdf](media://file_0000000000e008000000000003)",
		},
		{
			name:    "local target and label are escaped",
			message: model.Message{Type: model.MessageTypeImage, Media: []model.Media{{URL: "/tmp/a (1).jpg", Type: model.MediaTypeImage, Name: "a [1]"}}},
			want:    `![a \[1\]](/tmp/a%20%281%29.jpg)`,
			chinese: "![a \\[1\\]](/tmp/a%20%281%29.jpg)",
		},
		{
			name:    "location without a name still carries coordinates",
			message: model.Message{Type: model.MessageTypeLocation},
			payload: &content.Payload{Location: &content.Location{Latitude: 31.2304, Longitude: 121.4737}},
			want:    "[Location] 31.230400,121.473700",
			chinese: "[位置] 31.230400,121.473700",
		},
		{
			name:    "location with only an address does not repeat it",
			message: model.Message{Type: model.MessageTypeLocation},
			payload: &content.Payload{Location: &content.Location{Latitude: 31.2304, Longitude: 121.4737, Address: "上海市浦东新区"}},
			want:    "[Location|上海市浦东新区] 31.230400,121.473700",
			chinese: "[位置|上海市浦东新区] 31.230400,121.473700",
		},
		{
			name: "inline media and attachments are distinguished",
			message: model.Message{Type: model.MessageTypeMixed, Media: []model.Media{
				{URL: "media://file_0000000000e008000000000005", Type: model.MediaTypeImage, Name: "照片.jpg"},
				{URL: "media://file_0000000000e00800000000000m", Type: model.MediaTypeVideo, Name: "片段.mp4", DurationMilliseconds: 90000},
				{URL: "media://file_0000000000e008000000000003", Type: model.MediaTypeFile, Name: "报告.pdf", Size: 204800},
			}},
			want:    "![照片.jpg](media://file_0000000000e008000000000005)\n![Video 1:30](media://file_0000000000e00800000000000m)\n[File|报告.pdf 200.0 KB](media://file_0000000000e008000000000003)",
			chinese: "![照片.jpg](media://file_0000000000e008000000000005)\n![视频 1:30](media://file_0000000000e00800000000000m)\n[文件|报告.pdf 200.0 KB](media://file_0000000000e008000000000003)",
		},
		{
			name:    "system notice keeps its text",
			message: model.Message{Type: model.MessageTypeSystem, Content: "\"甲\" 拍了拍我"},
			want:    "\"甲\" 拍了拍我",
			chinese: "\"甲\" 拍了拍我",
		},
		{
			name:    "recall without text still says something",
			message: model.Message{Type: model.MessageTypeRecall},
			want:    "[Recalled message]",
			chinese: "[撤回消息]",
		},
		{
			name:    "unknown type falls back to its label",
			message: model.Message{Type: model.MessageTypeOther},
			want:    "[Message]",
			chinese: "[消息]",
		},
	}

	// Share actual renderer output with Web tests; fixed golden expectations above remain the oracle.
	type renderFixture struct {
		Name          string           `json:"name"`
		Type          string           `json:"type"`
		SourceContent string           `json:"sourceContent"`
		Media         []model.Media    `json:"media,omitempty"`
		Payload       *content.Payload `json:"payload,omitempty"`
		Content       string           `json:"content"`
	}
	var fixtures []renderFixture
	for _, test := range tests {
		got := content.Render(test.message, test.payload)
		t.Run(test.name, func(t *testing.T) {
			if got != test.want {
				t.Errorf("Render() = %q, want %q", got, test.want)
			}
			if chinese := content.RenderWithLanguage(test.message, test.payload, content.Chinese); chinese != test.chinese {
				t.Errorf("RenderWithLanguage(Chinese) = %q, want %q", chinese, test.chinese)
			}
		})
		if test.message.Type == model.MessageTypeForward {
			continue
		}
		if test.payload == nil || test.payload.Quote == nil {
			switch test.message.Type {
			case model.MessageTypeImage, model.MessageTypeVideo, model.MessageTypeVoice, model.MessageTypeSticker, model.MessageTypeFile, model.MessageTypeMixed:
			default:
				continue
			}
		}
		fixtures = append(fixtures, renderFixture{test.name, test.message.Type, test.message.Content, test.message.Media, test.payload, got})
	}
	if t.Failed() {
		return
	}
	data, err := json.Marshal(fixtures, jsontext.WithIndent("  "))
	if err != nil {
		t.Fatal(err)
	}
	data = append(data, '\n')
	const path = "testdata/render.json"
	if *updateRenderFixture {
		if err := os.WriteFile(path, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	committed, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(committed, data) {
		t.Fatal("render fixture is stale; run: go test ./pkg/channel/content -run '^TestRenderGolden$' -update-render-fixture")
	}
}

// TestPayloadRoundTrip fixes standard field JSON names to prevent spelling differences between Channels.
func TestPayloadRoundTrip(t *testing.T) {
	t.Parallel()
	raw := `{"quote":{"messageID":"m_1","senderName":"Bob","type":"text","content":"123"},"link":{"url":"https://example.com/","title":"标题","source":"链接"},"location":{"latitude":31.23,"longitude":121.47,"name":"某地"},"contact":{"contactID":"c1","name":"Alice"},"forward":{"title":"记录"},"transcript":"测试"}`
	var payload content.Payload
	if err := json.Unmarshal([]byte(raw), &payload); err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	var back map[string]any
	if err := json.Unmarshal(encoded, &back); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"quote", "link", "location", "contact", "forward", "transcript"} {
		if _, ok := back[key]; !ok {
			t.Errorf("round trip dropped %q: %s", key, encoded)
		}
	}
	var want map[string]any
	if err := json.Unmarshal([]byte(raw), &want); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(back, want) {
		t.Fatalf("payload wire fields changed: got %s, want %s", encoded, raw)
	}
}

// TestEmptyTypeLabels covers the fixed fallback labels without translating source data.
func TestEmptyTypeLabels(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ kind, want, chinese string }{
		{"text", "[Text]", "[文本]"}, {"image", "[Image]", "[图片]"}, {"video", "[Video]", "[视频]"},
		{"voice", "[Voice]", "[语音]"}, {"file", "[File]", "[文件]"}, {"sticker", "[Sticker]", "[动画表情]"},
		{"link", "[Link]", "[链接]"}, {"location", "[Location]", "[位置]"}, {"contact", "[Contact]", "[名片]"},
		{"forward", "[Forward]", "[合并转发]"}, {"mixed", "[Mixed]", "[图文]"}, {"system", "[System message]", "[系统消息]"},
		{"recall", "[Recalled message]", "[撤回消息]"}, {"other", "[Message]", "[消息]"}, {"", "[Message]", "[消息]"},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			if got := content.Render(model.Message{Type: tc.kind}, nil); got != tc.want {
				t.Fatalf("got %q; want %q", got, tc.want)
			}
			if got := content.RenderWithLanguage(model.Message{Type: tc.kind}, nil, content.Chinese); got != tc.chinese {
				t.Fatalf("Chinese got %q; want %q", got, tc.chinese)
			}
		})
	}
}

func TestForwardDepthNotice(t *testing.T) {
	t.Parallel()
	item := model.Submessage{Type: model.MessageTypeText, Content: "hidden"}
	for range 9 {
		item = model.Submessage{Type: model.MessageTypeForward, Submessages: []model.Submessage{item}}
	}
	for _, tc := range []struct {
		language content.Language
		want     string
	}{
		{content.English, "… (1 records omitted)"},
		{content.Chinese, "…（省略 1 条记录）"},
	} {
		t.Run(string(tc.language), func(t *testing.T) {
			got := content.RenderWithLanguage(model.Message{Type: model.MessageTypeForward, Submessages: item.Submessages}, nil, tc.language)
			if !strings.HasSuffix(got, "\n"+strings.Repeat(" ", 18)+tc.want) || strings.Contains(got, "hidden") {
				t.Fatalf("unexpected depth-limited forward: %q", got)
			}
		})
	}
}
