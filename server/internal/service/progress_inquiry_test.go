package service

import "testing"

func TestClassifyProgressInquiry(t *testing.T) {
	cases := []struct {
		text string
		want InquiryKind
	}{
		{"看下adclaw下面的工作情况", InquiryProgress},
		{"咋样了", InquiryProgress},
		{"我的任务进度咋样了", InquiryProgress},
		{"看下", InquiryClarify},
		{"看看", InquiryClarify},
		{"查一下", InquiryClarify},
		{"帮支付组看一下对账差异", InquiryNone},
		{"准备下周的客户上线材料", InquiryNone},
		{"再看一眼退款", InquiryNone},
		{"你是谁", InquiryNone},
	}
	for _, tc := range cases {
		if got := ClassifyProgressInquiry(tc.text); got != tc.want {
			t.Errorf("ClassifyProgressInquiry(%q) = %v, want %v", tc.text, got, tc.want)
		}
	}
}
