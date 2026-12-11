import assert from 'node:assert/strict'
import { test } from 'node:test'

import { describeUserAgent, joinMixed } from './user-agent.ts'

const cases: [string, string][] = [
  [
    'Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36 Edg/131.0.0.0',
    'Windows 上的 Edge',
  ],
  [
    'Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) HeadlessChrome/158.0.0.0 Safari/537.36 Edg/158.0.0.0',
    'Windows 上的 Edge',
  ],
  [
    'Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36',
    'Windows 上的 Chrome',
  ],
  [
    'Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36',
    'Mac 上的 Chrome',
  ],
  [
    'Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.1 Safari/605.1.15',
    'Mac 上的 Safari',
  ],
  [
    'Mozilla/5.0 (iPhone; CPU iPhone OS 18_1 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.1 Mobile/15E148 Safari/604.1',
    'iPhone 上的 Safari',
  ],
  [
    'Mozilla/5.0 (iPhone; CPU iPhone OS 18_1 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) CriOS/131.0.6778.73 Mobile/15E148 Safari/604.1',
    'iPhone 上的 Chrome',
  ],
  [
    'Mozilla/5.0 (iPad; CPU OS 17_6 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.6 Mobile/15E148 Safari/604.1',
    'iPad 上的 Safari',
  ],
  ['Mozilla/5.0 (X11; Linux x86_64; rv:133.0) Gecko/20100101 Firefox/133.0', 'Linux 上的 Firefox'],
  [
    'Mozilla/5.0 (Linux; Android 14; 23127PN0CC Build/UKQ1.230804.001; wv) AppleWebKit/537.36 (KHTML, like Gecko) Version/4.0 Chrome/122.0.6261.120 Mobile Safari/537.36 XWEB/1220133 MMWEBSDK/20240404 MMWEBID/2307 MicroMessenger/8.0.49.2600(0x28003133) WeChat/arm64 Weixin NetType/WIFI Language/zh_CN ABI/arm64',
    'Android 上的微信',
  ],
  [
    'Mozilla/5.0 (iPhone; CPU iPhone OS 17_5 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Mobile/15E148 MicroMessenger/8.0.50(0x1800323b) NetType/WIFI Language/zh_CN',
    'iPhone 上的微信',
  ],
  [
    'Mozilla/5.0 (Linux; U; Android 13; zh-cn; PGEM10 Build/TP1A.220905.001) AppleWebKit/537.36 (KHTML, like Gecko) Version/4.0 Chrome/109.0.5414.86 MQQBrowser/14.5 Mobile Safari/537.36',
    'Android 上的 QQ 浏览器',
  ],
  [
    'Mozilla/5.0 (Phone; OpenHarmony 5.0) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/114.0.0.0 Safari/537.36 ArkWeb/4.1.6.1 Mobile HuaweiBrowser/5.0.6.300',
    '鸿蒙上的华为浏览器',
  ],
  [
    'Mozilla/5.0 (Linux; Android 14; SAMSUNG SM-S9180) AppleWebKit/537.36 (KHTML, like Gecko) SamsungBrowser/26.0 Chrome/122.0.0.0 Mobile Safari/537.36',
    'Android 上的三星浏览器',
  ],
  [
    'Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36 OPR/115.0.0.0',
    'Windows 上的 Opera',
  ],
  [
    'Mozilla/5.0 (X11; CrOS x86_64 14541.0.0) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36',
    'ChromeOS 上的 Chrome',
  ],
  // WKWebView 之类：认得出系统，认不出浏览器
  ['Mozilla/5.0 (iPhone; CPU iPhone OS 18_1 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Mobile/15E148', 'iPhone 上的浏览器'],
  // 不是浏览器
  ['curl/8.4.0', '其他程序（curl）'],
  ['python-requests/2.31.0', '其他程序（python-requests）'],
  ['Go-http-client/1.1', '其他程序（Go-http-client）'],
  ['', '未知设备'],
  ['   ', '未知设备'],
  ['Mozilla/5.0 (compatible; Something)', '未知设备'],
  ['???', '未知设备'],
]

test('常见的浏览器、应用内浏览器和程序', () => {
  for (const [ua, expected] of cases) assert.equal(describeUserAgent(ua), expected, ua)
})

test('认不出的不把整串标识甩出来', () => {
  const long = `x-tool/${'9'.repeat(400)}`
  assert.equal(describeUserAgent(long), '其他程序（x-tool）')
  assert.ok(describeUserAgent(`${'a'.repeat(100)}/1`).length < 40)
})

test('中西文相接处才加空格', () => {
  assert.equal(joinMixed('Windows', '上的', 'Edge'), 'Windows 上的 Edge')
  assert.equal(joinMixed('鸿蒙', '上的', '华为浏览器'), '鸿蒙上的华为浏览器')
  assert.equal(joinMixed('Android', '上的', 'QQ 浏览器'), 'Android 上的 QQ 浏览器')
  assert.equal(joinMixed('', 'a'), 'a')
})
