import { describe, expect, it } from 'vitest';
import {
  deleteMenuLabel,
  deleteBlockedLabel,
  clipDeleteMenuLabel,
  deleteFailureMessage,
} from './delete-labels';

describe('deleteMenuLabel', () => {
  it('a clipless recording gets a plain delete label', () => {
    expect(deleteMenuLabel(1, 0)).toEqual({
      label: 'Delete recording',
      armedLabel: 'Click to confirm delete',
    });
  });

  it('a recording with clips says they are kept (the row survives as a stub)', () => {
    expect(deleteMenuLabel(1, 3)).toEqual({
      label: 'Delete recording (keeps 3 clips)',
      armedLabel: 'Click to confirm delete',
    });
  });

  it('a single clip is not pluralized', () => {
    expect(deleteMenuLabel(1, 1).label).toBe('Delete recording (keeps 1 clip)');
  });

  it('a clipless bulk selection carries the count in both labels', () => {
    expect(deleteMenuLabel(4, 0)).toEqual({
      label: 'Delete 4 recordings',
      armedLabel: 'Click to confirm delete (4)',
    });
  });

  it('a bulk selection with clips says how many are kept', () => {
    expect(deleteMenuLabel(2, 5)).toEqual({
      label: 'Delete 2 recordings (keeps 5 clips)',
      armedLabel: 'Click to confirm delete (2)',
    });
  });
});

describe('clipDeleteMenuLabel', () => {
  it('a single clip gets a plain delete label', () => {
    expect(clipDeleteMenuLabel(1)).toEqual({
      label: 'Delete clip',
      armedLabel: 'Click to confirm delete',
    });
  });

  it('a bulk selection carries the count in both labels', () => {
    expect(clipDeleteMenuLabel(3)).toEqual({
      label: 'Delete 3 clips',
      armedLabel: 'Click to confirm delete (3)',
    });
  });
});

describe('deleteBlockedLabel', () => {
  it('points a single already-videoless stub at deleting its clips', () => {
    expect(deleteBlockedLabel(1, 2)).toBe('Delete its 2 clips first');
  });

  it('a single clip is not pluralized', () => {
    expect(deleteBlockedLabel(1, 1)).toBe('Delete its 1 clip first');
  });

  it('a bulk all-stub selection uses their', () => {
    expect(deleteBlockedLabel(3, 7)).toBe('Delete their 7 clips first');
  });
});

describe('deleteFailureMessage', () => {
  it('names a single recording or clip and carries the core reason', () => {
    expect(deleteFailureMessage('recording', 1, 1, new Error('No match 12'))).toBe(
      'The recording was not deleted: No match 12',
    );
    expect(deleteFailureMessage('clip', 1, 1, new Error('Failed to fetch'))).toBe(
      'The clip was not deleted: Failed to fetch',
    );
  });

  it('counts the failures out of a bulk delete', () => {
    expect(deleteFailureMessage('recording', 2, 5, new Error('No match 3'))).toBe(
      '2 of 5 recordings were not deleted: No match 3',
    );
    expect(deleteFailureMessage('clip', 1, 4, new Error('No clip 9'))).toBe(
      '1 of 4 clips was not deleted: No clip 9',
    );
  });

  it('ends the sentence when there is no reason to give', () => {
    expect(deleteFailureMessage('recording', 1, 1, new Error(''))).toBe(
      'The recording was not deleted.',
    );
    expect(deleteFailureMessage('clip', 1, 1, null)).toBe('The clip was not deleted.');
  });
});
