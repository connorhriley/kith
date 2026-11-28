import { expect, it } from 'vitest';
import { commandTargetsFileForWrite, isReadOnlyShellCommand, isUnscopedShellMutation } from '../src/core/bash-guard.js';

it('does not treat find, fd, or awk mutations as read-only observation', () => {
  expect(isReadOnlyShellCommand('find . -name shared.txt -print')).toBe(true);
  expect(isReadOnlyShellCommand('fd src')).toBe(true);
  expect(isReadOnlyShellCommand("awk '{print $1}'")).toBe(true);
  expect(isReadOnlyShellCommand('ls src && git status')).toBe(true);

  for (const command of [
    'find . -name shared.txt -delete',
    'find . -exec rm {} +',
    'fd -x rm',
    'fd --exec rm',
    "awk '{print $1 > \"out.txt\"}'",
    "awk 'BEGIN { system(\"rm shared.txt\") }'",
  ]) {
    expect(isReadOnlyShellCommand(command), command).toBe(false);
    expect(isUnscopedShellMutation(command), command).toBe(true);
  }

  expect(commandTargetsFileForWrite('find . -name shared.txt -delete', 'shared.txt')).toBe(false);
  expect(isUnscopedShellMutation('ls src')).toBe(false);
  expect(isReadOnlyShellCommand('echo hello')).toBe(true);
});
