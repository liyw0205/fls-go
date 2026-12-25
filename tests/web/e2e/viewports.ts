const fullViewportMatrix = [
  { width: 360, height: 800 },
  { width: 390, height: 844 },
  { width: 430, height: 932 },
  { width: 1024, height: 768 },
  { width: 1280, height: 800 },
  { width: 1440, height: 900 },
] as const

const coreViewportMatrix = [
  { width: 360, height: 800 },
  { width: 1280, height: 800 },
] as const

export const viewportMatrix = process.env.FLS_GO_E2E_FULL_VIEWPORTS === '1' ? fullViewportMatrix : coreViewportMatrix

// Representative desktop + narrow phone widths for default responsive checks.
export const responsiveWidths = process.env.FLS_GO_E2E_FULL_VIEWPORTS === '1'
  ? [1440, 1280, 1024, 430, 390, 360]
  : [360, 1280]

export const coreViewports = viewportMatrix
