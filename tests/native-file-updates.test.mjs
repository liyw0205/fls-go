import assert from 'node:assert/strict';
import { test } from 'node:test';
import { requiredNativeFileTests, verifyNativeFileEvents } from '../packaging/native-file-updates.mjs';

function passing() {
  return [
    ...requiredNativeFileTests.flatMap(Test => Array.from({length:3}, () => ({ Package:'fls-go/internal/files', Action:'pass', Test }))),
    { Package:'fls-go/internal/files', Action:'pass' },
  ];
}

test('Native file proof requires all Windows tests in three complete rounds', () => {
  assert.equal(verifyNativeFileEvents(passing()).skipped, 0);
  for (const events of [[], passing().slice(1), passing().slice(0,-1), [...passing(), passing()[0]]]) {
    assert.throws(() => verifyNativeFileEvents(events));
  }
});

test('Native file proof rejects failed, skipped, unrelated and subtest-only evidence', () => {
  for (const event of [
    { Package:'fls-go/internal/files', Action:'fail', Test:requiredNativeFileTests[0] },
    { Package:'fls-go/internal/files', Action:'skip', Test:requiredNativeFileTests[0] },
    { Package:'fls-go/internal/store', Action:'pass' },
  ]) assert.throws(() => verifyNativeFileEvents([...passing(),event]));
  const events = passing().map(event => event.Test === requiredNativeFileTests[0] ? {...event,Test:event.Test+'/child'} : event);
  assert.throws(() => verifyNativeFileEvents(events));
});
