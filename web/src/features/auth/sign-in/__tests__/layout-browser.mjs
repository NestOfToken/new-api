/*
Copyright (C) 2023-2026 QuantumNous

This program is free software: you can redistribute it and/or modify
it under the terms of the GNU Affero General Public License as
published by the Free Software Foundation, either version 3 of the
License, or (at your option) any later version.

This program is distributed in the hope that it will be useful,
but WITHOUT ANY WARRANTY; without even the implied warranty of
MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
GNU Affero General Public License for more details.

You should have received a copy of the GNU Affero General Public License
along with this program. If not, see <https://www.gnu.org/licenses/>.

For commercial licensing, please contact support@quantumnous.com
*/
import assert from 'node:assert/strict'
import { spawn } from 'node:child_process'
import { existsSync } from 'node:fs'
import fs from 'node:fs/promises'
import http from 'node:http'
import path from 'node:path'
import { fileURLToPath } from 'node:url'

const __dirname = path.dirname(fileURLToPath(import.meta.url))
const root = path.resolve(__dirname, '../../../../../..')
const dist = path.join(root, 'web/dist')
const review = path.join(root, '.impeccable/review/auth')
const delay = (ms) => new Promise((resolve) => setTimeout(resolve, ms))
const fixtures = {
  system_name: '睿元云',
  register_enabled: true,
  password_login_enabled: true,
  user_agreement_enabled: true,
  privacy_policy_enabled: true,
}
let refreshWaiting = false
let releaseRefresh
let holdRefresh = true
let holdHomeRefresh = false
let homeRefreshWaiting = false
let releaseHomeRefresh
const server = http.createServer(async (req, res) => {
  const url = new URL(req.url, 'http://localhost')
  if (url.pathname.startsWith('/api/')) {
    res.setHeader('Content-Type', 'application/json')
    if (url.pathname === '/api/user/auth/refresh') {
      refreshWaiting = true
      if (holdRefresh) {
        await new Promise((resolve) => {
          releaseRefresh = resolve
        })
      }
      res.statusCode = 401
      return res.end(
        JSON.stringify({
          success: false,
          code: 'AUTH_REFRESH_INVALID',
          message: 'Authentication required',
        })
      )
    }
    let data = {}
    if (url.pathname === '/api/setup') data = { status: true }
    if (url.pathname === '/api/status') data = fixtures
    if (url.pathname === '/api/pricing') {
      return res.end(
        JSON.stringify({
          success: true,
          vendors: [
            { id: 1, name: 'OpenAI' },
            { id: 2, name: 'Anthropic' },
          ],
          data: [
            {
              model_name: 'gpt-4o',
              vendor_id: 1,
              supported_endpoint_types: ['openai'],
            },
            {
              model_name: 'claude-sonnet',
              vendor_id: 2,
              supported_endpoint_types: ['anthropic'],
            },
          ],
        })
      )
    }
    if (url.pathname === '/api/home_page_content') {
      if (holdHomeRefresh) {
        homeRefreshWaiting = true
        await new Promise((resolve) => {
          releaseHomeRefresh = resolve
        })
      }
      data = ''
    }
    if (url.pathname === '/api/notice') data = ''
    return res.end(JSON.stringify({ success: true, data }))
  }
  const types = {
    '.html': 'text/html',
    '.js': 'application/javascript',
    '.css': 'text/css',
    '.svg': 'image/svg+xml',
    '.webp': 'image/webp',
    '.woff2': 'font/woff2',
    '.png': 'image/png',
  }
  let file = path.resolve(dist, `.${decodeURIComponent(url.pathname)}`)
  if (!file.startsWith(dist + path.sep)) file = path.join(dist, 'index.html')
  try {
    if (!(await fs.stat(file)).isFile()) file = path.join(dist, 'index.html')
  } catch {
    file = path.join(dist, 'index.html')
  }
  res.setHeader(
    'Content-Type',
    types[path.extname(file)] || 'application/octet-stream'
  )
  res.end(await fs.readFile(file))
})
let chrome, socket
await (async () => {
  await fs.mkdir(review, { recursive: true })
  await new Promise((resolve) => server.listen(0, '127.0.0.1', resolve))
  const origin = `http://127.0.0.1:${server.address().port}`
  const profile = await fs.mkdtemp(path.join(review, 'chrome-'))
  const candidates = [
    process.env.CHROME_PATH,
    'C:\\Program Files\\Google\\Chrome\\Application\\chrome.exe',
    '/usr/bin/google-chrome',
    '/usr/bin/chromium',
    '/usr/bin/chromium-browser',
  ].filter(Boolean)
  const browserPath = candidates.find((candidate) => existsSync(candidate))
  assert(
    browserPath,
    'Install Chrome/Chromium or set CHROME_PATH to run browser layout regression tests'
  )
  chrome = spawn(
    browserPath,
    [
      '--headless=new',
      '--remote-debugging-port=0',
      '--no-first-run',
      '--no-default-browser-check',
      `--user-data-dir=${profile}`,
      'about:blank',
    ],
    { windowsHide: true, stdio: 'ignore' }
  )
  let port
  for (let i = 0; i < 100; i++) {
    try {
      port = Number(
        (
          await fs.readFile(path.join(profile, 'DevToolsActivePort'), 'utf8')
        ).split('\n')[0]
      )
      break
    } catch {
      await delay(100)
    }
  }
  assert(port, 'headless Chrome must start')
  const targets = await (await fetch(`http://127.0.0.1:${port}/json`)).json()
  socket = new WebSocket(
    targets.find((target) => target.type === 'page').webSocketDebuggerUrl
  )
  await new Promise((resolve, reject) => {
    socket.addEventListener('open', resolve, { once: true })
    socket.addEventListener('error', reject, { once: true })
  })
  let sequence = 0
  const pending = new Map(),
    errors = []
  socket.addEventListener('message', ({ data }) => {
    const event = JSON.parse(data)
    if (event.id) {
      const request = pending.get(event.id)
      if (request) {
        pending.delete(event.id)
        if (event.error) request.reject(event.error)
        else request.resolve(event.result)
      }
    }
    if (event.method === 'Runtime.exceptionThrown') {
      errors.push(
        event.params.exceptionDetails.exception?.description ||
          event.params.exceptionDetails.text
      )
    }
  })
  const send = (method, params = {}) =>
    new Promise((resolve, reject) => {
      const id = ++sequence
      pending.set(id, { resolve, reject })
      socket.send(JSON.stringify({ id, method, params }))
    })
  const evaluate = async (expression) => {
    const result = await send('Runtime.evaluate', {
      expression:
        typeof expression === 'function' ? `(${expression})()` : expression,
      returnByValue: true,
      awaitPromise: true,
    })
    if (result.exceptionDetails) {
      throw new Error(JSON.stringify(result.exceptionDetails))
    }
    return result.result.value
  }
  const until = async (expression, name) => {
    for (let i = 0; i < 250; i++) {
      try {
        if (await evaluate(expression)) return
      } catch {}
      await delay(40)
    }
    const diagnostic = JSON.stringify({
      errors,
      diagnostic: await evaluate(() => ({
        path: location.pathname,
        surface: document.querySelector('[data-lf-public-surface]')?.dataset
          .lfPublicSurface,
        galaxy: document.querySelector('.or-galaxy')?.dataset,
        moving: !!document.querySelector('.lf-public-galaxy-flight'),
      })),
    })
    process.stderr.write(`${diagnostic}\n`)
    const shot = await send('Page.captureScreenshot', { format: 'png' })
    await fs.writeFile(
      path.join(review, 'failed.png'),
      Buffer.from(shot.data, 'base64')
    )
    throw new Error(`Timed out: ${name}`)
  }
  const settle = () =>
    evaluate(
      `Promise.all(document.getAnimations().filter(a=>Number.isFinite(a.effect?.getComputedTiming().iterations)).map(a=>a.finished.catch(()=>{}))).then(()=>document.fonts.ready).then(()=>new Promise(r=>requestAnimationFrame(()=>requestAnimationFrame(r)))).then(()=>true)`
    )
  const screenshot = async (name) => {
    await evaluate(`window.scrollTo({top:0,behavior:'instant'})`)
    await settle()
    const capture = await send('Page.captureScreenshot', {
      format: 'png',
      captureBeyondViewport: true,
    })
    await fs.writeFile(
      path.join(review, `${name}.png`),
      Buffer.from(capture.data, 'base64')
    )
  }
  const geometry = () =>
    evaluate(
      `(()=>{const art=document.querySelector('.lf-sign-in-art'),panel=document.querySelector('.lf-sign-in-panel');return {width:innerWidth,overflow:document.documentElement.scrollWidth>innerWidth,art:art?.getBoundingClientRect().toJSON(),panel:panel?.getBoundingClientRect().toJSON(),input:document.querySelector('input[name=username]')?.getBoundingClientRect().toJSON(),rootName:getComputedStyle(document.documentElement).viewTransitionName}})()`
    )
  await send('Page.enable')
  await send('Runtime.enable')
  await send('Emulation.setDeviceMetricsOverride', {
    width: 1440,
    height: 1000,
    deviceScaleFactor: 1,
    mobile: false,
  })
  await send('Page.addScriptToEvaluateOnNewDocument', {
    source: `localStorage.setItem('newapi:default:cache-version','default-v1');localStorage.setItem('i18nextLng','zhCN');window.__authTransitions=[];if(document.startViewTransition){const original=document.startViewTransition.bind(document);document.startViewTransition=(...args)=>{const t=original(...args);const item={ready:false,done:false,error:null};window.__authTransitions.push(item);t.ready.then(()=>item.ready=true,e=>item.error=String(e));t.finished.then(()=>item.done=true);return t}}`,
  })
  // Record only public artwork frames. The login form is never snapshotted.
  await send('Page.addScriptToEvaluateOnNewDocument', {
    source: `(${function () {
      window.galaxyDraws = 0
      const clear = CanvasRenderingContext2D.prototype.clearRect
      CanvasRenderingContext2D.prototype.clearRect = function (...args) {
        if (this.canvas.matches('.or-galaxy-back')) window.galaxyDraws++
        return clear.apply(this, args)
      }
    }})()`,
  })
  const sampleGalaxy = async () => {
    const sample = await evaluate(async () => {
      let draws = window.galaxyDraws
      let frames = 0
      const refreshes = 12
      for (let i = 0; i < refreshes; i++) {
        await new Promise(requestAnimationFrame)
        if (draws !== window.galaxyDraws) frames++
        draws = window.galaxyDraws
      }
      return { frames, refreshes }
    })
    assert(
      sample.frames >= sample.refreshes * 0.8,
      'galaxy follows browser refreshes'
    )
    return sample
  }

  const waitForGalaxy = async (mode) => {
    await until(
      `!!document.querySelector('[data-public-galaxy-anchor="${mode}"] .lf-public-galaxy-host:not([hidden]) .or-galaxy[data-ready=true]') && !document.querySelector('.lf-public-galaxy-flight')`,
      `live galaxy settled on ${mode}`
    )
    await settle()
    assert.equal(
      await evaluate(
        () => document.querySelectorAll('.lf-public-galaxy-host').length
      ),
      1
    )
  }
  const startFlightProbe = () =>
    evaluate(() => {
      const canvas = document.querySelector('.or-galaxy-back')
      const frames = []
      window.flightFrames = frames
      let draws = window.galaxyDraws
      function record() {
        if (window.flightFrames !== frames) return
        const flight = document.querySelector(
          '.lf-public-galaxy-flight[data-moving]'
        )
        const home = document.querySelector('.lf-ruiyuan-opening')
        const host = document.querySelector('.lf-public-galaxy-host')
        frames.push({
          moving: !!flight,
          drawn: window.galaxyDraws !== draws,
          center: host?.style.getPropertyValue('--lf-core-x'),
          singleScene:
            canvas.isConnected &&
            document.querySelectorAll('.or-galaxy-back').length === 1,
          fallbackHidden:
            getComputedStyle(
              document.querySelector('.lf-shared-scene-fallback')
            ).visibility === 'hidden',
          visible: !!document.querySelector('[data-lf-public-surface]'),
          inert: !flight || (flight.inert && host.inert),
          width: home?.getBoundingClientRect().width,
          clip: home?.closest('.lf-home')?.style.clipPath,
          credentialFields:
            !home || !!document.querySelector('input[type=password]'),
        })
        draws = window.galaxyDraws
        requestAnimationFrame(record)
      }
      record()
    })
  const finishFlightProbe = async (mode) => {
    await waitForGalaxy(mode)
    const frames = await evaluate(() => {
      const observations = window.flightFrames
      window.flightFrames = null
      return observations
    })
    const flight = frames.filter((frame) => frame.moving)
    assert(
      new Set(flight.map((frame) => frame.center)).size >= 3,
      'the galaxy travels through intermediate positions'
    )
    assert(
      flight.filter((frame) => frame.drawn).length >= flight.length * 0.8,
      'the galaxy continues drawing throughout the transfer'
    )
    assert(
      frames.every(
        (frame) =>
          frame.singleScene &&
          frame.fallbackHidden &&
          frame.visible &&
          frame.inert
      ),
      'one live scene stays visible and inert while moving'
    )
    const home = frames.filter((frame) => frame.width !== undefined)
    assert(
      home.every((frame) => !frame.credentialFields && !frame.clip),
      'no credential fields or clipping on the home surface'
    )
    assert(
      home.every((frame) => Math.abs(frame.width - home[0].width) < 1),
      'the home background does not resize during transfer'
    )
    assert(
      await evaluate(
        () => document.querySelector('.or-galaxy-back') === window.homeCanvas
      ),
      'the original canvas stays mounted'
    )
    assert.deepEqual(
      await evaluate(() => window.__authTransitions),
      [],
      'no browser snapshot of the login form'
    )
    return {
      frames: frames.length,
      movingFrames: flight.length,
      homeWidth: home[0]?.width,
    }
  }

  await send('Page.navigate', { url: `${origin}/` })
  await until(`!!document.querySelector('.lf-ruiyuan-hero')`, 'homepage')
  await waitForGalaxy('home')
  await evaluate(() => {
    window.homeCanvas = document.querySelector('.or-galaxy-back')
  })
  const homePerformance = await sampleGalaxy()
  const homepageOpacity = await evaluate(
    () =>
      getComputedStyle(document.querySelector('.lf-ruiyuan-opening')).opacity
  )
  await screenshot('homepage')
  assert.equal(
    await evaluate(
      `[...document.querySelectorAll('header a[href="/sign-in"], header a[href="/sign-up"]')].filter(link=>link.getClientRects().length>0).length`
    ),
    1,
    'the homepage has one visible unified authentication entry'
  )
  await evaluate(`document.querySelector('a[href="/sign-in"]').click()`)
  for (let i = 0; i < 100 && !refreshWaiting; i++) await delay(30)
  assert(
    refreshWaiting,
    'real sign-in guard should request authentication resolution'
  )
  assert.equal(
    await evaluate(`!!document.querySelector('.lf-sign-in')`),
    false,
    'form must not mount before guard resolution'
  )
  holdRefresh = false
  await startFlightProbe()
  releaseRefresh()
  await until(`!!document.querySelector('.lf-sign-in')`, 'sign-in after guard')
  const entrance = await finishFlightProbe('sign-in')
  let dimensions = await geometry()
  assert(
    dimensions.panel.left >= dimensions.art.right - 1,
    'desktop has side-by-side art and form'
  )
  assert(
    dimensions.input.height >= 48,
    'form controls preserve approved desktop size'
  )
  assert.equal(
    dimensions.rootName,
    'none',
    'credential form must not be captured in a root snapshot'
  )
  const loginPerformance = await sampleGalaxy()
  await evaluate(`document.querySelector('.lf-ribbon-playback').click()`)
  await until(
    `document.querySelector('.or-galaxy')?.dataset.playing==='false'`,
    'paused artwork'
  )
  await screenshot('desktop')
  assert(
    await evaluate(async () => {
      const canvas = document.querySelector('.or-galaxy-back')
      const first = canvas.toDataURL()
      for (let i = 0; i < 5; i++) await new Promise(requestAnimationFrame)
      return first === canvas.toDataURL()
    }),
    'pause stops the rendered artwork'
  )
  await evaluate(
    `window.__sharedAuthArt=document.querySelector('.lf-sign-in-art');document.querySelectorAll('.lf-auth-tabs [role=tab]')[1].click()`
  )
  await until(
    `!!document.querySelector('input[name=confirmPassword]')`,
    'registration panel'
  )
  assert.equal(
    await evaluate(`location.pathname`),
    '/sign-in',
    'registration uses the same route'
  )
  assert(
    await evaluate(
      `document.querySelector('.lf-sign-in-art')===window.__sharedAuthArt`
    ),
    'switching modes retains the running artwork'
  )
  assert.equal(
    await evaluate(
      `document.querySelector('input[name=password]').autocomplete`
    ),
    'new-password'
  )
  assert.equal(
    await evaluate(
      () => document.querySelector('input[name=confirmPassword]').autocomplete
    ),
    'new-password'
  )
  await screenshot('desktop-register')
  await evaluate(
    `document.querySelectorAll('.lf-auth-tabs [role=tab]')[0].click()`
  )
  await until(
    `!!document.querySelector('input[name=username]')&&!document.querySelector('input[name=confirmPassword]')`,
    'return to login panel'
  )

  holdHomeRefresh = true
  await evaluate(() => {
    document.querySelector('.lf-ribbon-playback').click()
    document.querySelector('input[name=username]').value = 'local-preview-user'
    document.querySelector('input[name=password]').value =
      'local-preview-password'
  })
  await startFlightProbe()
  await evaluate(`document.querySelector('.lf-sign-in-back').click()`)
  for (let i = 0; i < 100 && !homeRefreshWaiting; i++) await delay(20)
  assert(
    homeRefreshWaiting,
    'returning home starts a background content refresh'
  )
  assert(
    await evaluate(`!!document.querySelector('.lf-ruiyuan-hero')`),
    'the cached homepage stays visible during refresh'
  )
  assert.equal(
    await evaluate(
      () =>
        document.querySelectorAll('.lf-sign-in, input[type=password]').length
    ),
    0,
    'no outgoing password form remains in the document'
  )
  holdHomeRefresh = false
  releaseHomeRefresh()
  const returnHome = await finishFlightProbe('home')
  assert.equal(
    await evaluate(
      () =>
        getComputedStyle(document.querySelector('.lf-ruiyuan-opening')).opacity
    ),
    homepageOpacity
  )
  await sampleGalaxy()
  await evaluate('window.scrollTo(0,600)')
  await until('window.scrollY===600', 'home scroll')
  await evaluate(`document.querySelector('a[href="/sign-in"]').click()`)
  await until(
    `!!document.querySelector('.lf-sign-in')`,
    'sign-in from middle of homepage'
  )
  await waitForGalaxy('sign-in')
  await evaluate('history.back()')
  await until(
    `!!document.querySelector('.lf-ruiyuan-hero')&&window.scrollY===600`,
    'homepage scroll restored'
  )
  await waitForGalaxy('home')
  await evaluate('window.scrollTo(0, 0)')
  await until('window.scrollY === 0', 'hero visible again')
  await evaluate(`document.querySelector('a[href="/sign-in"]').click()`)
  await until(
    `!!document.querySelector('.lf-public-galaxy-flight[data-moving] .lf-public-galaxy-host[data-mode="sign-in"]')`,
    'interruptible login entrance'
  )
  await evaluate('history.back()')
  await until(
    `!!document.querySelector('[data-lf-public-surface=home]')`,
    'return during entrance'
  )
  await waitForGalaxy('home')
  assert.equal(
    await evaluate(
      () =>
        document.querySelectorAll('.lf-sign-in, input[type=password]').length
    ),
    0,
    'interrupted transition leaves no retained form'
  )
  assert.equal(
    await evaluate(
      `getComputedStyle(document.querySelector('[data-lf-public-surface=home]')).clipPath`
    ),
    'none',
    'interrupting the transition leaves the current page fully visible'
  )
  await send('Page.navigate', {
    url: `${origin}/sign-up?redirect=%2Fpricing&aff=browser-invite`,
  })
  await until(
    `location.pathname==='/sign-in'&&new URLSearchParams(location.search).get('mode')==='register'&&!!document.querySelector('input[name=confirmPassword]')`,
    'legacy registration link opens the combined panel'
  )
  assert.equal(
    await evaluate(`new URLSearchParams(location.search).get('redirect')`),
    '/pricing'
  )
  assert.equal(await evaluate(`localStorage.getItem('aff')`), 'browser-invite')
  await evaluate(
    `document.querySelectorAll('.lf-auth-tabs [role=tab]')[0].click()`
  )
  await until(`!!document.querySelector('.lf-sign-in')`, 'direct login')
  await waitForGalaxy('sign-in')
  await evaluate(`document.querySelector('.lf-ribbon-playback').click()`)
  for (const width of [390, 320]) {
    await send('Emulation.setDeviceMetricsOverride', {
      width,
      height: 1000,
      deviceScaleFactor: 1,
      mobile: true,
    })
    await settle()
    dimensions = await geometry()
    assert.equal(dimensions.overflow, false, `no overflow at ${width}`)
    assert(
      dimensions.panel.top >= dimensions.art.bottom - 1,
      'mobile stacks artwork above form'
    )
    assert(
      await evaluate(() => {
        const art = document.querySelector('.lf-sign-in-art')
        return (
          art.contains(document.querySelector('.or-galaxy-back')) &&
          getComputedStyle(art).overflowY === 'clip' &&
          document.querySelector('.lf-sign-in-galaxy').getBoundingClientRect()
            .bottom <=
            art.getBoundingClientRect().bottom + 1
        )
      }),
      'resized galaxy stays above the mobile login form'
    )
    await screenshot(width === 390 ? 'mobile' : 'mobile-320')
    await evaluate(
      `document.querySelectorAll('.lf-auth-tabs [role=tab]')[1].click()`
    )
    await until(
      `!!document.querySelector('input[name=confirmPassword]')`,
      'mobile registration'
    )
    await settle()
    const registrationGeometry = await geometry()
    assert.equal(
      registrationGeometry.overflow,
      false,
      `registration has no overflow at ${width}`
    )
    assert(
      registrationGeometry.panel.top >= registrationGeometry.art.bottom - 1,
      'mobile registration stays below the artwork'
    )
    await screenshot(width === 390 ? 'mobile-register' : 'mobile-register-320')
    await evaluate(
      `document.querySelectorAll('.lf-auth-tabs [role=tab]')[0].click()`
    )
    await until(
      `!document.querySelector('input[name=confirmPassword]')`,
      'mobile login'
    )
  }
  await send('Emulation.setCPUThrottlingRate', { rate: 4 })
  await evaluate(`document.querySelector('.lf-ribbon-playback').click()`)
  const throttledMobilePerformance = await sampleGalaxy()
  await evaluate(`document.querySelector('.lf-ribbon-playback').click()`)
  await send('Emulation.setCPUThrottlingRate', { rate: 1 })
  await evaluate(`document.querySelector('.lf-sign-in-back').click()`)
  await until(
    `!!document.querySelector('[data-lf-public-surface=home]')`,
    'mobile background return'
  )
  const mobileBackgroundDuring = await evaluate(
    `(()=>{const home=document.querySelector('[data-lf-public-surface=home]');return {width:home.querySelector('.lf-ruiyuan-opening').getBoundingClientRect().width,clip:getComputedStyle(home).clipPath}})()`
  )
  assert.equal(
    mobileBackgroundDuring.clip,
    'none',
    'mobile homepage background also avoids a temporary clipping context'
  )
  await waitForGalaxy('home')
  assert.equal(
    await evaluate(
      `[...document.querySelectorAll('header a[href="/sign-in"], header a[href="/sign-up"]')].filter(link=>link.getClientRects().length>0).length`
    ),
    1,
    'the mobile homepage keeps one visible authentication entry'
  )
  await screenshot('mobile-home')
  assert(
    Math.abs(
      (await evaluate(
        `document.querySelector('[data-lf-public-surface=home] .lf-ruiyuan-opening').getBoundingClientRect().width`
      )) - mobileBackgroundDuring.width
    ) < 1,
    'mobile background keeps the same width after the reveal finishes'
  )
  await send('Page.navigate', { url: `${origin}/sign-in?redirect=%2Fpricing` })
  await waitForGalaxy('sign-in')
  await evaluate(`document.querySelector('.lf-ribbon-playback').click()`)
  await send('Emulation.setDeviceMetricsOverride', {
    width: 1440,
    height: 1000,
    deviceScaleFactor: 1,
    mobile: false,
  })
  await evaluate(`document.documentElement.classList.add('dark')`)
  await screenshot('desktop-dark')
  await send('Emulation.setDeviceMetricsOverride', {
    width: 390,
    height: 1000,
    deviceScaleFactor: 1,
    mobile: true,
  })
  await screenshot('mobile-dark')
  await evaluate(`document.documentElement.classList.remove('dark')`)
  await send('Emulation.setEmulatedMedia', {
    features: [{ name: 'prefers-reduced-motion', value: 'reduce' }],
  })
  assert.equal(
    await evaluate(
      `getComputedStyle(document.querySelector('.lf-ribbon-playback')).display`
    ),
    'none',
    'reduced motion must not offer a misleading resume action'
  )
  await screenshot('mobile-reduced')
  await evaluate(`document.querySelector('.lf-sign-in-back').click()`)
  await until(
    `!!document.querySelector('[data-lf-public-surface=home]')`,
    'reduced-motion return'
  )
  assert.equal(
    await evaluate(
      () =>
        document.querySelectorAll('.lf-sign-in, .lf-public-galaxy-flight')
          .length
    ),
    0,
    'reduced motion retains no exiting layout or transfer'
  )
  await send('Page.navigate', { url: `${origin}/sign-in?redirect=%2Fpricing` })
  await until(
    `!!document.querySelector('[data-lf-public-surface=sign-in]')`,
    'reduced-motion direct login'
  )
  Object.assign(fixtures, {
    passkey_login: true,
    github_oauth: true,
    discord_oauth: true,
    oidc_enabled: true,
    oidc_display_name: 'Enterprise single sign-on',
    linuxdo_oauth: true,
    telegram_oauth: true,
    custom_oauth_providers: [
      {
        slug: 'enterprise',
        name: 'Enterprise identity provider with a long display name',
        authorization_endpoint: 'https://example.invalid',
      },
    ],
  })
  await send('Page.reload')
  await until(
    `!!document.querySelector('.lf-sign-in') && document.querySelector('.lf-sign-in-panel').textContent.includes('GitHub')`,
    'alternative login layout'
  )
  await settle()
  assert.equal(
    (await geometry()).overflow,
    false,
    'alternative methods do not overflow mobile'
  )
  await screenshot('mobile-alternatives')
  await send('Page.addScriptToEvaluateOnNewDocument', {
    source: `localStorage.setItem('i18nextLng','fr')`,
  })
  await send('Emulation.setDeviceMetricsOverride', {
    width: 320,
    height: 1000,
    deviceScaleFactor: 1,
    mobile: true,
  })
  await send('Page.navigate', { url: origin })
  await until(
    `!!document.querySelector('.lf-home-header')&&[...document.querySelectorAll('header a[href="/sign-in"]')].some(link=>link.textContent.includes('Connexion'))`,
    'translated mobile homepage'
  )
  await settle()
  assert(
    await evaluate(`(()=>{
    const entry=[...document.querySelectorAll('header a[href="/sign-in"]')].find(link=>link.getClientRects().length);
    const controls=entry.parentElement.getBoundingClientRect();
    const brand=document.querySelector('.lf-home-header .public-brand-link').getBoundingClientRect();
    const button=entry.getBoundingClientRect();
    return controls.right<=innerWidth && button.left>=brand.right;
  })()`),
    'the translated mobile authentication entry fits without covering the brand or pushing navigation offscreen'
  )
  await screenshot('mobile-home-fr')
  assert.equal(errors.length, 0, errors.join('\n'))
  const result = {
    result: 'passed',
    homepageOpacity,
    entrance,
    returnHome,
    homePerformance,
    loginPerformance,
    throttledMobilePerformance,
    checks: [
      'one visible authentication entry in the desktop and mobile headers',
      'real route guard precedes form mount',
      'one live galaxy moves between home and login without exposing the fallback',
      'the scene follows refreshes and playback can be paused',
      'the form unmounts without a native view transition snapshot',
      'return and interrupted navigation preserve the home background and scroll position',
      'legacy registration preserves redirect and affiliate code',
      'login and registration share one route and artwork at desktop, 390 and 320 widths',
      'dark theme, reduced motion, mobile alternatives and French header fit',
      'no runtime exceptions',
    ],
    screenshots: review,
  }
  await fs.writeFile(
    path.join(review, 'results.json'),
    JSON.stringify(result, null, 2)
  )
  process.stdout.write(`${JSON.stringify(result, null, 2)}\n`)
})()
  .catch((error) => {
    process.stderr.write(`${error.stack || JSON.stringify(error)}\n`)
    process.exitCode = 1
  })
  .finally(() => {
    releaseRefresh?.()
    releaseHomeRefresh?.()
    socket?.close()
    chrome?.kill()
    server.closeAllConnections()
    server.close()
  })
