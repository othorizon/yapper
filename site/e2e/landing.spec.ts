import { expect, test, type Page } from '@playwright/test'

const site = new URL('../dist/index.html', import.meta.url).href

async function seek(page: Page, at: number) {
  await page.evaluate((p) => window.scrollTo(0, p * innerHeight), at)
  await page.waitForFunction((p) => {
    const progress = document.querySelector<HTMLElement>('.stage')?.style.getPropertyValue('--progress')
    return progress && Math.abs(Number(progress) * 6.6 - p) < 0.003
  }, at)
}

async function fits(page: Page, selector: string) {
  const elements = page.locator(selector)
  expect(await elements.count()).toBeGreaterThan(0)
  const clipped = await elements.evaluateAll((els) =>
    els
      .filter((el) => {
        const { left, top, right, bottom } = el.getBoundingClientRect()
        return left < -1 || top < -1 || right > innerWidth + 1 || bottom > innerHeight + 1
      })
      .map((e) => e.className),
  )
  expect(clipped).toEqual([])
}

test('the complete story is reversible using native scroll alone', async ({ page }) => {
  const external: string[] = []
  page.on('request', (req) => {
    if (/^https?:/.test(req.url())) external.push(req.url())
  })
  await page.goto(site)
  await expect(page.locator('h1')).toContainText('你只管说')
  const chapter = page.locator('.chapter')
  const stage = page.locator('.stage')
  const start = await stage.getAttribute('style')
  await page.keyboard.press('PageDown')
  await expect(chapter).toHaveText('语音听写')
  await seek(page, 1.06)
  await expect(page.locator('.dictation')).toHaveText('把收藏图标，嗯，改成珊瑚红。')
  await seek(page, 1.32)
  await expect(page.locator('.dictation')).toHaveText('把收藏图标改成珊瑚红。')
  await seek(page, 2.28)
  await expect(chapter).toHaveText('截图备注')
  await expect(page.locator('.crop')).toHaveCSS('opacity', '1')
  await expect(page.locator('.ink path').first()).toHaveAttribute('stroke-dashoffset', '0')
  await seek(page, 3.03)
  await expect(chapter).toHaveText('录屏讲解')
  await expect(page.locator('.note').nth(1)).toHaveCSS('opacity', '1')
  const frame = await page.locator('.album').first().getAttribute('style')
  await seek(page, 4.32)
  await expect(chapter).toHaveText('派发给 Agent')
  await expect(page.locator('.destination')).toHaveText(['我的 Codex', 'Mia 的 Claude Code', '我的 Codex'])
  await expect(page.locator('.sleeve').nth(1)).toHaveCSS('border-radius', '15%')
  await seek(page, 5.68)
  await expect(chapter).toHaveText('项目全景')
  await expect(page.locator('.signal span')).toHaveText(['风险预警', '决策建议', '项目日报'])
  await expect(page.locator('.signal').last()).toHaveCSS('opacity', '1')
  await page.keyboard.press('End')
  await expect(page.locator('.finale')).toHaveCSS('opacity', '1')
  await seek(page, 3.03)
  expect(await page.locator('.album').first().getAttribute('style')).toBe(frame)
  await page.keyboard.press('Home')
  await expect(stage).toHaveAttribute('style', start!)
  expect(external).toEqual([])
})

for (const [width, height] of [
  [320, 640],
  [390, 844],
  [728, 800],
  [1366, 768],
]) {
  test('content fits at ' + width + ' × ' + height, async ({ page }) => {
    await page.setViewportSize({ width, height })
    await page.goto(site + (width === 320 || width === 1366 ? '?lang=en' : ''))
    await expect(page.locator('.stage')).toBeVisible()
    await fits(page, 'header,h1,.voice,.scroll,footer button,footer a')
    for (const [p, selector] of [
      [1.06, '.dictation'],
      [2.29, '.crop,.vinyl + .shot .phrase'],
      [3.05, '.timeline'],
      [4.32, '.summary,.phrase,.destination div,.album'],
      [5.65, '.team,.signal'],
      [6.6, '.finale,.mascot'],
    ] as const) {
      await seek(page, p)
      await fits(page, selector)
      await expect(page.locator('button,a,nav,dialog,audio,video,input,[role=button],[tabindex]')).toHaveCount(
        2,
      )
      expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBe(width)
    }
  })
}

test('scrolling with WebGL disabled uses the local artwork', async ({ page }) => {
  await page.addInitScript(() => {
    const getContext = HTMLCanvasElement.prototype.getContext
    Object.defineProperty(HTMLCanvasElement.prototype, 'getContext', {
      value(this: HTMLCanvasElement, type: string, ...args: unknown[]) {
        return type.startsWith('webgl') ? null : Reflect.apply(getContext, this, [type, ...args])
      },
    })
  })
  await page.goto(site + '?lang=en')
  await expect(page.locator('h1')).toContainText('You speak.')
  await expect(page.locator('.poster')).toBeVisible()
  await expect(page.locator('.bubble')).toHaveCSS('background-image', /data:image\/webp/)
  await page.mouse.wheel(0, 900)
  await expect(page.locator('.chapter')).toHaveText('Dictation')
  await seek(page, 5.6)
  await expect(page.locator('.globe')).toHaveCSS('opacity', '1')
  await expect(page.locator('.chapter')).toHaveText('Project overview')
})

test('scroll starts the soundtrack, manual pause survives subsequent scrolling', async ({ page }) => {
  await page.addInitScript(() => {
    // Meter the final output without depending on speakers on the test machine.
    const connect = AudioNode.prototype.connect
    Object.defineProperty(AudioNode.prototype, 'connect', {
      value(this: AudioNode, destination: AudioNode, ...args: unknown[]) {
        if (destination === this.context.destination) {
          const meter = this.context.createAnalyser()
          Reflect.apply(connect, this, [meter])
          const samples = new Float32Array(meter.fftSize)
          Object.defineProperty(window, 'meter', {
            get() {
              meter.getFloatTimeDomainData(samples)
              return { peak: Math.max(...samples), state: meter.context.state }
            },
          })
        }
        return Reflect.apply(connect, this, [destination, ...args])
      },
    })
  })
  await page.goto(site)
  const repo = page.getByRole('link', { name: 'GitHub' })
  await expect(repo).toHaveAttribute('href', 'https://github.com/othorizon/yapper')
  await expect(repo).toHaveAttribute('target', '_blank')
  const play = page.getByRole('button', { name: '播放音乐' })
  const pause = page.getByRole('button', { name: '暂停音乐' })
  const meter = () =>
    page.evaluate(() => (window as Window & { meter?: { peak: number; state: string } }).meter)
  expect(await meter()).toBeUndefined()
  await page.mouse.wheel(0, 180)
  await expect(pause).toBeVisible()
  await expect.poll(async () => (await meter())?.peak).toBeGreaterThan(0.001)
  await seek(page, 3.03)
  await expect(pause).toBeVisible()
  await pause.click()
  await expect.poll(async () => (await meter())?.state).toBe('suspended')
  await seek(page, 5.62)
  expect((await meter())?.state).toBe('suspended')
  await play.click()
  await expect.poll(async () => (await meter())?.state).toBe('running')
  await expect.poll(async () => (await meter())?.peak).toBeGreaterThan(0.001)
  await expect(page.locator('.chapter')).toHaveText('项目全景')
})

test('an autoplay rejection leaves the music control usable', async ({ page }) => {
  await page.addInitScript(() => {
    const resume = AudioContext.prototype.resume
    let first = true
    AudioContext.prototype.resume = function () {
      if (first) {
        first = false
        return Promise.reject(new DOMException('Playback needs activation', 'NotAllowedError'))
      }
      return resume.call(this)
    }
  })
  await page.goto(site)
  await seek(page, 2.25)
  await page.getByRole('button', { name: '播放音乐' }).click()
  await expect(page.getByRole('button', { name: '暂停音乐' })).toBeVisible()
  await expect(page.locator('.chapter')).toHaveText('截图备注')
})

test('the fawn greets the visitor only in the finale and settles into the idle animation', async ({ page }) => {
  await page.emulateMedia({ reducedMotion: 'no-preference' })
  await page.goto(site)
  const fawn = page.locator('.fawn .mascot')
  await expect(fawn).toHaveCount(0)
  await page.keyboard.press('End')
  await expect(fawn).toBeVisible()
  const sheet = () => fawn.evaluate((el) => getComputedStyle(el, '::before').backgroundImage.length)
  await expect.poll(sheet).toBeGreaterThan(1000)
  const hello = await sheet()
  await expect.poll(sheet).not.toBe(hello)
  const frame = () => fawn.evaluate((el) => getComputedStyle(el, '::before').backgroundPosition)
  const idle = await frame()
  await expect.poll(frame).not.toBe(idle)
  await page.emulateMedia({ reducedMotion: 'reduce' })
  await expect.poll(frame).toBe('0% 0%')
  await expect.poll(sheet).not.toBe(hello)
  await seek(page, 5.4)
  await expect(fawn).toHaveCount(0)
})
