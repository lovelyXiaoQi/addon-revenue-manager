import assert from 'node:assert/strict'
import { test } from 'node:test'

import { initialCrop, magnification, moveCrop, nativeZoom, sameCrop, smallSource, stepCrop, workScale, zoomCrop, zoomCropAt, zoomOf } from './crop-model.ts'

test('992 × 558 居中保留完整宽度，触边时不露底，原比例不丢像素', () => {
  const size = { width: 992, height: 558 }
  const c = initialCrop(size)
  assert.deepEqual(c, { x: 0, y: 41, width: 992, height: 475 })
  assert.deepEqual(moveCrop(size, c, -300, -500), { ...c, y: 83 })
  assert.deepEqual(moveCrop(size, c, 20, 300), { ...c, y: 0 })
  for (const factor of [1, 5, 10, 20, 40]) {
    const exact = { width: 94 * factor, height: 45 * factor }
    assert.deepEqual(initialCrop(exact), { x: 0, y: 0, ...exact })
  }
})

test('宽图、长图缩放时按原图像素取景，放大后允许横向和纵向移动', () => {
  for (const size of [{ width: 1920, height: 1080 }, { width: 940, height: 280 }, { width: 1080, height: 1920 }, { width: 4096, height: 4096 }]) {
    let frame = initialCrop(size)
    for (const zoom of [1.01, 2, 3.77, 4, 10, 1.12, 1]) {
      frame = zoomCrop(size, frame, zoom)
      assert.ok(Math.abs(frame.width * 45 - frame.height * 94) <= 47)
      assert.ok(frame.x + frame.width <= size.width && frame.y + frame.height <= size.height)
      const corner = moveCrop(size, frame, -99999, -99999)
      assert.equal(corner.x + corner.width, size.width)
      assert.equal(corner.y + corner.height, size.height)
      if (zoom === 2) assert.ok(corner.x > 0 && corner.y > 0 && !sameCrop(frame, corner))
    }
  }
})

test('滚轮、双指缩放以光标或两指中点为中心：缩放前后这一点还在框里的同一位置，出边时贴边', () => {
  const size = { width: 1920, height: 1080 }
  const full = initialCrop(size)
  const point = (f: typeof full, u: number, v: number) => [f.x + u * f.width, f.y + v * f.height]
  for (const [u, v] of [[0.25, 0.5], [0.8, 0.3], [0.5, 0.5]] as const) {
    const zoomed = zoomCropAt(size, full, 2, u, v)
    const [px, py] = point(full, u, v)
    const [qx, qy] = point(zoomed, u, v)
    assert.ok(Math.abs((px ?? 0) - (qx ?? 0)) <= 1 && Math.abs((py ?? 0) - (qy ?? 0)) <= 1)
    assert.ok(Math.abs(zoomOf(size, zoomed) - 2) < 0.01)
  }
  const corner = zoomCropAt(size, full, 3, 0, 0)
  assert.ok(corner.x >= 0 && corner.y >= 0)
  // 回到 1 倍时是完整大小，但宽图上不跳回居中；跳回居中的是「重置」（initialCrop）。
  const right = moveCrop(size, zoomCropAt(size, full, 2), -500, 0)
  const back = zoomCropAt(size, right, 1)
  assert.deepEqual([back.width, back.height], [full.width, full.height])
  assert.ok(back.x + back.width <= size.width && back.y + back.height <= size.height)
  assert.deepEqual(zoomCrop(size, full, 1), full)
})

test('方向键每次挪取景框宽度的 1%，Shift 是 10%，至少 1 像素；方向和拖动一样（按左键图片往左走）', () => {
  const size = { width: 1600, height: 1200 }
  const frame = zoomCropAt(size, initialCrop(size), 2)
  const left = stepCrop(size, frame, 'ArrowLeft', false)
  assert.deepEqual(left && [left.x - frame.x, left.y - frame.y], [8, 0])
  const down = stepCrop(size, frame, 'ArrowDown', true)
  assert.deepEqual(down && [down.x - frame.x, down.y - frame.y], [0, -80])
  const tiny = { width: 60, height: 40 }
  const small = initialCrop(tiny)
  assert.equal(stepCrop(tiny, zoomCropAt(tiny, small, 2), 'ArrowRight', false)?.width, zoomCropAt(tiny, small, 2).width)
  assert.equal(stepCrop(size, frame, 'Enter', false), null)
  const edge = moveCrop(size, frame, -99999, 0)
  assert.equal(stepCrop(size, edge, 'ArrowLeft', true)?.x, edge.x)
})

test('放大倍数按服务端的工作图算：先缩成取景最宽 1880、总像素不超过 250 万的工作图，再从取景框缩成 940 宽', () => {
  assert.equal(workScale({ width: 940, height: 450 }), 1)
  assert.equal(workScale({ width: 1880, height: 900 }), 1)
  assert.equal(workScale({ width: 4000, height: 1915 }), 0.47)
  assert.ok(Math.abs(workScale({ width: 4000, height: 4000 }) - Math.sqrt(2_500_000 / 16_000_000)) < 1e-9)
  const big = { width: 4000, height: 1915 }
  assert.equal(magnification(big, initialCrop(big)), 1)
  assert.equal(magnification(big, zoomCropAt(big, initialCrop(big), 2)), 1)
  assert.ok(Math.abs(magnification(big, zoomCropAt(big, initialCrop(big), 4)) - 2) < 0.01)
  const small = { width: 600, height: 287 }
  assert.ok(Math.abs(magnification(small, initialCrop(small)) - 940 / 600) < 1e-9)
})

test('滑杆上「取景正好 940 宽」的刻度：大图在 200%，中等的图在中间，整张都不够 940 宽的图没有刻度', () => {
  assert.equal(nativeZoom({ width: 4000, height: 1915 }), 200)
  assert.equal(nativeZoom({ width: 1880, height: 900 }), 200)
  assert.equal(nativeZoom({ width: 1200, height: 574 }), 128)
  assert.equal(nativeZoom({ width: 600, height: 287 }), null)
  assert.equal(smallSource({ width: 600, height: 287 }), true)
  assert.equal(smallSource({ width: 940, height: 450 }), false)
  assert.equal(smallSource({ width: 2000, height: 400 }), true)
})
