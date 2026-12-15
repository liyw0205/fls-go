import { expect, it } from 'vitest'
import { validPackageRequirement } from '../../../web/src/dependencies'

it.each([
  'requests',
  'requests[socks]>=2,<3',
  'package_name==1.2.3',
  'example.pkg~=4.1',
])('accepts a supported package requirement: %s', value => {
  expect(validPackageRequirement(value)).toBe(true)
})

it.each([
  '',
  '-option',
  'requests; import os',
  'requests @ https://example.test/archive.whl',
  'requests[unsafe extra]',
  `${'a'.repeat(129)}>=1`,
])('rejects an invalid or executable package requirement: %s', value => {
  expect(validPackageRequirement(value)).toBe(false)
})
