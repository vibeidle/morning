package content_test

import (
	"encoding/json/jsontext"
	"testing"

	"github.com/vibeidle/morning/pkg/channel/content"
	"github.com/vibeidle/morning/pkg/channel/model"
)

func TestRenderLanguageFallback(t *testing.T) {
	t.Parallel()
	for _, language := range []content.Language{content.English, "", "unknown"} {
		t.Run(string(language), func(t *testing.T) {
			message := model.Message{Type: model.MessageTypeVoice, Media: []model.Media{{Type: model.MediaTypeVoice}}}
			got := content.RenderWithLanguage(message, &content.Payload{Transcript: "Source words"}, language)
			if want := "[Voice]\nTranscript: Source words"; got != want {
				t.Fatalf("got %q; want %q", got, want)
			}
		})
	}
}

func TestRenderLanguageDetails(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name             string
		message          model.Message
		payload          *content.Payload
		english, chinese string
	}{
		{
			name: "unnamed image and file",
			message: model.Message{Type: model.MessageTypeMixed, Media: []model.Media{
				{Type: model.MediaTypeImage, URL: "https://example.com/a (1).jpg"},
				{Type: model.MediaTypeFile, URL: "media://file_0000000000e008000000000004", Size: 1},
			}},
			english: "![Image](https://example.com/a%20%281%29.jpg)\n[File|File 1 B](media://file_0000000000e008000000000004)",
			chinese: "![图片](https://example.com/a%20%281%29.jpg)\n[文件|文件 1 B](media://file_0000000000e008000000000004)",
		},
		{
			name: "missing media targets",
			message: model.Message{Type: model.MessageTypeMixed, Media: []model.Media{
				{Type: model.MediaTypeImage}, {Type: model.MediaTypeSticker}, {Type: model.MediaTypeVoice}, {Type: model.MediaTypeFile},
			}},
			english: "[Image]\n[Sticker]\n[Voice]\n[File|File unavailable]",
			chinese: "[图片]\n[动画表情]\n[语音]\n[文件|文件 获取失败]",
		},
		{
			name:    "label words in source data stay unchanged",
			message: model.Message{Type: model.MessageTypeFile, Content: "Transcript: Image 图片", Media: []model.Media{{Type: model.MediaTypeFile, Name: "File[报告]\\.pdf", URL: "media://file_0000000000e008000000000000 (1)"}}},
			payload: &content.Payload{Quote: &content.Quote{SenderName: "Quote]引用", Content: "[Voice]\n转写：Transcript: source"}},
			english: "> [Quote|Quote\\]引用]\n> [Voice]\n> 转写：Transcript: source\n\n[File|File\\[报告\\]\\\\.pdf](media://file_0000000000e008000000000000%20%281%29)\nTranscript: Image 图片",
			chinese: "> [引用|Quote\\]引用]\n> [Voice]\n> 转写：Transcript: source\n\n[文件|File\\[报告\\]\\\\.pdf](media://file_0000000000e008000000000000%20%281%29)\nTranscript: Image 图片",
		},
		{
			name:    "link source and title match label words",
			message: model.Message{Type: model.MessageTypeLink},
			payload: &content.Payload{Link: &content.Link{URL: "https://example.com/Link (1)", Source: "Link[来源]", Title: "Cover[封面]", Description: "Transcript: [Image]", Thumbnail: "media://file_0000000000e008000000000001"}},
			english: "[Link\\[来源\\]|Cover\\[封面\\]](https://example.com/Link%20%281%29)\nTranscript: [Image]\n![Cover](media://file_0000000000e008000000000001)",
			chinese: "[Link\\[来源\\]|Cover\\[封面\\]](https://example.com/Link%20%281%29)\nTranscript: [Image]\n![封面](media://file_0000000000e008000000000001)",
		},
		{
			name: "nested forward renders structured child in selected language",
			message: model.Message{Type: model.MessageTypeForward, Submessages: []model.Submessage{{Type: model.MessageTypeForward, Submessages: []model.Submessage{
				{Type: model.MessageTypeVoice, Media: []model.Media{{Type: model.MediaTypeVoice, URL: "media://file_0000000000e00800000000000q"}}, Payload: jsontext.Value(`{"transcript":"Transcript: source"}`)},
				{Type: model.MessageTypeText, Content: "[Forward|Chat history]"},
			}}}},
			english: "[Forward|Chat history]\n  [Forward|Chat history]\n    ![Voice](media://file_0000000000e00800000000000q)\n    Transcript: Transcript: source\n    [Forward|Chat history]",
			chinese: "[合并转发|聊天记录]\n  [合并转发|聊天记录]\n    ![语音](media://file_0000000000e00800000000000q)\n    转写：Transcript: source\n    [Forward|Chat history]",
		},
		{
			name:    "reference deduplication does not depend on label language",
			message: model.Message{Type: model.MessageTypeImage, Content: "![Image](https://example.com/image)", Media: []model.Media{{Type: model.MediaTypeImage, URL: "https://example.com/image"}}},
			english: "![Image](https://example.com/image)",
			chinese: "![图片](https://example.com/image)",
		},
		{
			name:    "source caption matching Chinese labels stays intact",
			message: model.Message{Type: model.MessageTypeImage, Content: "![图片](https://example.com/image)", Media: []model.Media{{Type: model.MediaTypeImage, URL: "https://example.com/image"}}},
			english: "![Image](https://example.com/image)\n![图片](https://example.com/image)",
			chinese: "![图片](https://example.com/image)\n![图片](https://example.com/image)",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := content.Render(tc.message, tc.payload); got != tc.english {
				t.Errorf("Render() = %q; want %q", got, tc.english)
			}
			if got := content.RenderWithLanguage(tc.message, tc.payload, content.Chinese); got != tc.chinese {
				t.Errorf("Chinese got %q; want %q", got, tc.chinese)
			}
		})
	}
}
