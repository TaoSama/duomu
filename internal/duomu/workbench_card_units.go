package duomu

import (
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

// wbFigure is a card's whole value: a number, or "3 / 5", and a unit.
type wbFigure struct {
	number float64
	of     string // " / 5"
	unit   string
}

var wbFigureText = regexp.MustCompile(`^([-+]?(?:\d{1,3}(?:,\d{3})+|\d+)(?:\.\d+)?(?:[eE][-+]\d{1,3})?)(\s*/\s*\d+(?:\.\d+)?)?(\s*)(.*)$`)

// wbUnits are the units a card shows. Anything else after a number may be an
// address, a name or an account ("12 Elm Street"), so the list is closed.
var wbUnits = func() map[string]bool {
	units := map[string]bool{}
	for _, list := range []string{
		// energy, power, electricity
		"Wh kWh MWh GWh TWh J kJ MJ GJ cal kcal Cal W mW kW MW GW VA kVA var kvar A mA V mV kV Ah mAh Ω kΩ Hz kHz MHz GHz C",
		// climate, light, sound, health
		"°C °F ℃ ℉ ° rad deg K Pa hPa kPa MPa bar mbar psi mmHg inHg ppm ppb lx lm cd dB dBA dBm mSv μSv µSv pH bpm rpm AQI UV",
		// length, area, volume, mass, speed
		"nm μm µm mm cm m km in ft yd mi mm² cm² m² km² ha ft² mm³ cm³ m³ ft³ mL ml L gal CCF mg μg µg g kg t oz lb lbs kn mph kph kmh",
		// data, network
		"bit b B KB MB GB TB PB KiB MiB GiB TiB PiB bps kbps Kbps Mbps Gbps kbit Mbit Gbit QPS TPS RPM TPM",
		// time
		"ns μs µs ms s sec secs second seconds min mins minute minutes h hr hrs hour hours d day days wk week weeks month months y yr year years",
		"秒 毫秒 分 分钟 小时 时 天 日 周 星期 个月 月 年 岁",
		// money
		"$ ¥ € £ ￥ USD CNY RMB EUR GBP JPY HKD TWD KRW SGD AUD CAD INR cents 元 块 角 美元 欧元 日元 港元 港币 英镑 人民币",
		// shares
		"% ％ ‰ x X × pp pt pts point points 倍 折 成 分贝 度 百分点",
		// Chinese measures
		"千瓦时 度电 瓦 千瓦 伏 安 米 厘米 毫米 千米 公里 平方米 立方米 升 毫升 克 千克 公斤 斤 吨 千卡 大卡 卡",
		// counts
		"个 项 条 件 本 册 篇 章 页 字 词 句 行 列 张 幅 份 部 集 首 曲 期 次 回 趟 步 圈 组 场 局 人 位 只 台 辆 架 把 瓶 杯 盒 包 袋 箱 单 笔 封 则 段 处 种 类 批 轮 颗 粒 片 枚 套 支 副 棵 股 票 人次 会话 请求 消息 任务 记录 笔记 文件 照片",
		"count counts item items record records entry entries row rows book books note notes page pages word words char chars line lines file files photo photos video videos song songs episode episodes article articles post posts",
		"task tasks todo todos issue issues PR PRs commit commits message messages msg msgs email emails request requests req reqs call calls query queries error errors event events session sessions job jobs run runs build builds test tests alert alerts",
		"token tokens tok user users people person visit visits view views click clicks star stars like likes comment comments follower followers order orders sale sales trip trips place places city cities time times step steps rep reps set sets lap laps floors cup cups device devices light lights account accounts",
	} {
		for unit := range strings.FieldsSeq(list) {
			units[unit] = true
		}
	}
	return units
}()

// A count can be scaled: "428.5M tok", "1.2 万次".
var wbUnitScale = regexp.MustCompile(`^(?:[kKMBGT]|[十百千]?万|[千百十]|亿)\s*`)

func wbKnownUnit(unit string) bool {
	if unit == "" || wbUnits[unit] {
		return true
	}
	if scale := wbUnitScale.FindString(unit); scale != "" && (len(scale) == len(unit) || wbUnits[unit[len(scale):]]) {
		return true
	}
	// "/min", "kWh/m²"
	head, per, ok := strings.Cut(unit, "/")
	if !ok || strings.Contains(per, "/") {
		return false
	}
	head, per = strings.TrimSpace(head), strings.TrimSpace(per)
	return per != "" && wbUnits[per] && (head == "" || wbKnownUnit(head))
}

// parseWBFigure reads the whole value or nothing of it.
func parseWBFigure(value string) (wbFigure, bool) {
	match := wbFigureText.FindStringSubmatch(value)
	if match == nil {
		return wbFigure{}, false
	}
	number, of, gap, unit := match[1], match[2], match[3], strings.TrimSpace(match[4])
	if !wbKnownUnit(unit) {
		return wbFigure{}, false
	}
	// Written like a house number: "221B", "12b", "12/34".
	if gap == "" && !strings.Contains(number, ".") && len(unit) == 1 && unicode.IsLetter(rune(unit[0])) ||
		of != "" && unit == "" && !strings.HasPrefix(of, " ") {
		return wbFigure{}, false
	}
	v, err := strconv.ParseFloat(strings.ReplaceAll(number, ",", ""), 64)
	return wbFigure{number: v, of: of, unit: unit}, err == nil
}
