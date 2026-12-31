package catalog

import (
	"encoding/json"
	"strings"
	"unicode"
)

func validCatalogChannel(provider string, workType WorkType) bool {
	switch provider {
	case "tmdb":
		return workType == WorkMovie || workType == WorkTV
	case "anilist":
		return workType == WorkAnime
	default:
		return false
	}
}

func normalizeCatalogFormat(provider string, workType WorkType, format string) string {
	if provider == "tmdb" {
		return string(workType)
	}
	if provider != "anilist" {
		return ""
	}
	format = strings.ToLower(strings.TrimSpace(format))
	switch format {
	case "tv", "tv_short", "movie", "special", "ova", "ona", "music":
		return format
	default:
		return ""
	}
}

func IsLegacyCatalogWork(provider, workType string) bool {
	return provider == "tmdb" && workType == string(WorkAnime)
}

func encodeLookupNames(primary, original string, extras ...string) (string, error) {
	names := make([]string, 0, 2+len(extras))
	names = append(names, primary, original)
	names = append(names, extras...)
	return encodeLookupNameList(names)
}

func encodeLookupNameList(values []string) (string, error) {
	names := make([]string, 0, len(values))
	seen := make(map[string]struct{}, len(values))
	for _, value := range values {
		trimmed := normalizeTitle(value)
		if trimmed == "" {
			continue
		}
		key := strings.ToLower(trimmed)
		if _, exists := seen[key]; exists {
			continue
		}
		seen[key] = struct{}{}
		names = append(names, trimmed)
	}
	encoded, err := json.Marshal(names)
	if err != nil {
		return "", err
	}
	return string(encoded), nil
}

func decodeLookupNames(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	var names []string
	if err := json.Unmarshal([]byte(raw), &names); err != nil {
		return nil
	}
	result := make([]string, 0, len(names))
	for _, name := range names {
		if trimmed := normalizeTitle(name); trimmed != "" {
			result = append(result, trimmed)
		}
	}
	return result
}

func removeLookupNames(values []string, removals ...string) []string {
	blocked := make(map[string]struct{}, len(removals))
	for _, removal := range removals {
		key := strings.ToLower(normalizeTitle(removal))
		if key != "" {
			blocked[key] = struct{}{}
		}
	}
	result := make([]string, 0, len(values))
	for _, value := range values {
		trimmed := normalizeTitle(value)
		if trimmed == "" {
			continue
		}
		if _, exists := blocked[strings.ToLower(trimmed)]; exists {
			continue
		}
		result = append(result, trimmed)
	}
	return result
}

func searchTitleKey(value string) string {
	var builder strings.Builder
	for _, r := range strings.TrimSpace(value) {
		if r >= 0xFF01 && r <= 0xFF5E {
			r -= 0xFEE0
		}
		r = unicode.ToLower(r)
		if simplified, ok := searchTitleSimplified[r]; ok {
			r = simplified
		}
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			builder.WriteRune(r)
		}
	}
	return builder.String()
}

var searchTitleSimplified = map[rune]rune{
	'愛': '爱', '敗': '败', '寶': '宝', '貝': '贝', '筆': '笔', '變': '变',
	'賓': '宾', '補': '补', '財': '财', '殘': '残', '艙': '舱', '產': '产',
	'場': '场', '車': '车', '稱': '称', '齒': '齿', '衝': '冲', '蟲': '虫',
	'寵': '宠', '處': '处', '觸': '触', '傳': '传', '純': '纯', '詞': '词',
	'賜': '赐', '聰': '聪', '從': '从', '貸': '贷', '擔': '担', '膽': '胆',
	'導': '导', '燈': '灯', '敵': '敌', '點': '点', '電': '电', '調': '调',
	'東': '东', '動': '动', '鬥': '斗', '闘': '斗', '獨': '独', '讀': '读',
	'鍛': '锻', '斷': '断', '對': '对', '惡': '恶', '髮': '发', '販': '贩',
	'飯': '饭', '範': '范', '飛': '飞', '費': '费', '紛': '纷', '風': '风',
	'豐': '丰', '鳳': '凤', '負': '负', '複': '复', '縛': '缚', '該': '该',
	'蓋': '盖', '綱': '纲', '鋼': '钢', '個': '个', '給': '给', '宮': '宫',
	'貢': '贡', '關': '关', '觀': '观', '館': '馆', '規': '规', '歸': '归',
	'貴': '贵', '國': '国', '號': '号', '賀': '贺', '紅': '红', '後': '后',
	'護': '护', '畫': '画', '話': '话', '懷': '怀', '歡': '欢', '環': '环',
	'黃': '黄', '輝': '辉', '毀': '毁', '會': '会', '繪': '绘', '貨': '货',
	'機': '机', '擊': '击', '績': '绩', '雞': '鸡', '級': '级', '紀': '纪',
	'計': '计', '記': '记', '繼': '继', '間': '间', '監': '监', '簡': '简',
	'見': '见', '劍': '剑', '艦': '舰', '腳': '脚', '結': '结', '節': '节',
	'盡': '尽', '緊': '紧', '進': '进', '經': '经', '競': '竞', '舊': '旧',
	'舉': '举', '劇': '剧', '據': '据', '懼': '惧', '絕': '绝', '覺': '觉',
	'開': '开', '課': '课', '礦': '矿', '來': '来', '賴': '赖', '瀨': '濑',
	'藍': '蓝', '蘭': '兰', '覽': '览', '樂': '乐', '類': '类', '離': '离',
	'裡': '里', '禮': '礼', '曆': '历', '歷': '历', '麗': '丽', '蓮': '莲',
	'聯': '联', '臉': '脸', '煉': '炼', '練': '练', '鍊': '炼', '戀': '恋',
	'糧': '粮', '療': '疗', '獵': '猎', '臨': '临', '齡': '龄', '靈': '灵',
	'領': '领', '龍': '龙', '錄': '录', '綠': '绿', '論': '论', '羅': '罗',
	'馬': '马', '碼': '码', '買': '买', '麥': '麦', '賣': '卖', '貓': '猫',
	'貿': '贸', '麼': '么', '門': '门', '們': '们', '夢': '梦', '謎': '谜',
	'糸': '丝', '麵': '面', '滅': '灭', '難': '难', '腦': '脑', '鳥': '鸟',
	'諾': '诺', '盤': '盘', '賠': '赔', '貧': '贫', '頻': '频', '評': '评',
	'齊': '齐', '騎': '骑', '氣': '气', '簽': '签', '籤': '签', '錢': '钱',
	'強': '强', '牆': '墙', '請': '请', '權': '权', '確': '确', '讓': '让',
	'繞': '绕', '熱': '热', '認': '认', '賽': '赛', '殺': '杀', '賞': '赏',
	'設': '设', '昇': '升', '聲': '声', '勝': '胜', '聖': '圣', '師': '师',
	'詩': '诗', '時': '时', '識': '识', '視': '视', '試': '试', '書': '书',
	'術': '术', '數': '数', '雙': '双', '誰': '谁', '說': '说', '絲': '丝',
	'蘇': '苏', '訴': '诉', '肅': '肃', '隨': '随', '歲': '岁', '縮': '缩',
	'臺': '台', '貪': '贪', '談': '谈', '討': '讨', '題': '题', '體': '体',
	'貼': '贴', '鐵': '铁', '聽': '听', '銅': '铜', '統': '统', '頭': '头',
	'圖': '图', '灣': '湾', '萬': '万', '網': '网', '圍': '围', '維': '维',
	'為': '为', '衛': '卫', '聞': '闻', '穩': '稳', '無': '无', '誤': '误',
	'習': '习', '細': '细', '戲': '戏', '險': '险', '顯': '显', '現': '现',
	'線': '线', '鄉': '乡', '詳': '详', '曉': '晓', '寫': '写', '興': '兴',
	'虛': '虚', '許': '许', '續': '续', '學': '学', '詢': '询', '訊': '讯',
	'訓': '训', '亞': '亚', '煙': '烟', '驗': '验', '瑤': '瑶', '藥': '药',
	'爺': '爷', '葉': '叶', '業': '业', '異': '异', '義': '义', '憶': '忆',
	'藝': '艺', '議': '议', '銀': '银', '飲': '饮', '應': '应', '贏': '赢',
	'擁': '拥', '遊': '游', '於': '于', '魚': '鱼', '與': '与', '語': '语',
	'預': '预', '員': '员', '園': '园', '願': '愿', '約': '约', '粵': '粤',
	'雲': '云', '運': '运', '雜': '杂', '暫': '暂', '贊': '赞', '讚': '赞',
	'責': '责', '擇': '择', '賊': '贼', '贈': '赠', '戰': '战', '長': '长',
	'這': '这', '著': '着', '偵': '侦', '診': '诊', '爭': '争', '睜': '睁',
	'織': '织', '職': '职', '紙': '纸', '製': '制', '質': '质', '終': '终',
	'種': '种', '眾': '众', '諸': '诸', '豬': '猪', '築': '筑', '轉': '转',
	'賺': '赚', '裝': '装', '資': '资', '總': '总', '組': '组',
}
