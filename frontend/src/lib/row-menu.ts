// Which rows a table's right-click menu acts on, and when it closes on its own. Pure (React-free) so it
// unit-tests in plain Node (see row-menu.test.ts); MatchTable's recording and clip tables both use it.
//
// Recording and clip ids are SQLite rowids with no AUTOINCREMENT, so once the newest row is deleted the
// next row inserted gets its id (see row-selection.ts). A menu still open on the deleted row would then
// act on that new row: a delete there sends DELETE for the new recording or clip. So a menu acts only
// while the row it was opened on is listed, and closes once that row leaves the list.

/**
 * The rows the menu opened on `clickedId` acts on: the whole multi-selection when the clicked row is
 * part of it, otherwise just that row. Only rows still listed count. The tables already drop a row
 * from the selection once it leaves the list (see row-selection.ts), so this is a second guard: a
 * selected id that isn't listed would show "3 SELECTED" for two rows and send a delete for a row
 * that is gone. None at all once the clicked row itself is gone: the menu is closing (see
 * keepMenuListed), and its items must not act on what is left of the selection meanwhile.
 */
export function menuTargetIds(
  selection: ReadonlySet<number>,
  clickedId: number,
  isListed: (id: number) => boolean,
): number[] {
  if (!isListed(clickedId)) return [];
  const ids = selection.has(clickedId) ? [...selection] : [clickedId];
  return ids.filter(isListed);
}

/**
 * The open `menu`, or null once the row it was opened on (`clickedId(menu)`) has left the list: its
 * delete is done (asked for here, from the player or another window), or a sweep took it. The very
 * same value while that row is listed, so a table that keeps it in state doesn't re-render on every
 * list change.
 */
export function keepMenuListed<M>(
  menu: M | null,
  clickedId: (menu: M) => number,
  isListed: (id: number) => boolean,
): M | null {
  return menu !== null && !isListed(clickedId(menu)) ? null : menu;
}
