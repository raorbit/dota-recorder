import { describe, expect, it } from 'vitest';
import { keepMenuListed, menuTargetIds } from './row-menu';

const listed = (...ids: number[]) => {
  const set = new Set(ids);
  return (id: number): boolean => set.has(id);
};

describe('menuTargetIds', () => {
  it('acts on the whole selection when the clicked row is part of it', () => {
    expect(menuTargetIds(new Set([7, 8, 9]), 8, listed(7, 8, 9))).toEqual([7, 8, 9]);
  });

  it('acts on just the clicked row when it is outside the selection', () => {
    expect(menuTargetIds(new Set([7, 8]), 9, listed(7, 8, 9))).toEqual([9]);
    expect(menuTargetIds(new Set(), 9, listed(9))).toEqual([9]);
  });

  it('leaves out a selected row that is no longer listed', () => {
    // 7 was deleted on its own from its menu, which kept it selected; then 8 and 9 were Ctrl-clicked.
    expect(menuTargetIds(new Set([7, 8, 9]), 8, listed(8, 9))).toEqual([8, 9]);
  });

  it('acts on nothing once the clicked row is no longer listed', () => {
    // Its delete was done while the menu was open: not on it, nor on the rest of the selection.
    expect(menuTargetIds(new Set([7, 8]), 8, listed(7))).toEqual([]);
    expect(menuTargetIds(new Set(), 9, listed())).toEqual([]);
  });
});

describe('keepMenuListed', () => {
  const clickedId = (menu: { readonly id: number }): number => menu.id;

  it('keeps the very same menu while its row is listed', () => {
    const menu = { id: 8 };
    expect(keepMenuListed(menu, clickedId, listed(7, 8))).toBe(menu);
    expect(keepMenuListed(null, clickedId, listed(7, 8))).toBeNull();
  });

  it('closes the menu once its row leaves the list', () => {
    expect(keepMenuListed({ id: 8 }, clickedId, listed(7))).toBeNull();
  });

  it('keeps a menu on a deleted row from acting on a new row that gets its id', () => {
    // Recording 12, the newest, is queued for deletion and its menu is opened again ("Deleting…").
    let menu = keepMenuListed({ id: 12 }, clickedId, listed(3, 12));
    // The delete is done and drops the row.
    menu = keepMenuListed(menu, clickedId, listed(3));
    // A recording made next takes id 12: the menu stays closed, with nothing to act on.
    menu = keepMenuListed(menu, clickedId, listed(3, 12));

    expect(menu).toBeNull();
  });
});
