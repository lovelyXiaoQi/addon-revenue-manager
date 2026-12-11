// 首帧之前：按保存的偏好切换深浅色，避免深色主题先闪一下浅色；再把上一次缓存的界面主色盖上，避免先闪一下默认色。
// 偏好的键名和取值与 src/lib/theme.tsx 保持一致；主色的缓存格式与 src/lib/accent.ts、src/app/accent-style.ts 保持一致。
// 只在应用里（index.html）用：登录页不引这个文件，一律是默认的配色。
;(function () {
  // 一组令牌拼成声明；名字、取值里有不该有的字符就整组不用
  function declarations(set) {
    var out = []
    for (var name in set) {
      var value = set[name]
      if (!/^[a-z0-9-]{1,20}$/.test(name) || typeof value !== 'string' || !/^[#a-z0-9(),./% -]{1,160}$/.test(value)) return null
      out.push('--' + name + ':' + value)
    }
    return out.join(';')
  }

  var stored = null
  try {
    stored = window.localStorage.getItem('arris-theme')
  } catch {
    // 浏览器禁用了本地存储：跟随系统
  }
  var dark =
    stored === 'dark' ||
    (stored !== 'light' && window.matchMedia('(prefers-color-scheme: dark)').matches)
  document.documentElement.classList.toggle('dark', dark)

  // 界面主色：{v: 1, accent, light: {令牌: 取值}, dark: {…}}。读不懂、取值里有不该有的字符的，一概不用。
  try {
    var cache = JSON.parse(window.localStorage.getItem('arris-accent') || 'null')
    if (!cache || cache.v !== 1) return
    var light = declarations(cache.light)
    var darkBlock = declarations(cache.dark)
    if (!light || !darkBlock) return
    var style = document.createElement('style')
    style.id = 'arris-accent'
    style.textContent = 'html:root{' + light + '}html:root.dark{' + darkBlock + '}'
    document.head.appendChild(style)
  } catch {
    // 没有缓存、读不出来：先用默认色
  }
})()
