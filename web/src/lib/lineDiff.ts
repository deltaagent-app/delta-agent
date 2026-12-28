/** One line of a difference: kept, taken out or put in. */
export interface DiffLine {
  op: "same" | "del" | "add";
  text: string;
}

/**
 * The line difference from before to after, whole: every line of both is in
 * it, so nothing is hidden from who approves the change. It keeps the longest
 * common run of lines; past a size where finding that would stall the page,
 * everything between the equal start and end counts as replaced.
 */
export function lineDiff(before: string, after: string): DiffLine[] {
  const a = before ? before.split("\n") : [];
  const b = after ? after.split("\n") : [];
  let start = 0;
  while (start < a.length && start < b.length && a[start] === b[start]) start++;
  let end = 0;
  while (end < a.length - start && end < b.length - start && a[a.length - 1 - end] === b[b.length - 1 - end]) end++;
  const x = a.slice(start, a.length - end);
  const y = b.slice(start, b.length - end);
  const same = (text: string): DiffLine => ({ op: "same", text });
  const del = (text: string): DiffLine => ({ op: "del", text });
  const add = (text: string): DiffLine => ({ op: "add", text });
  let middle: DiffLine[];
  if (x.length * y.length > 4_000_000) {
    middle = [...x.map(del), ...y.map(add)];
  } else {
    // common[i][j]: the longest common run of x from i and y from j.
    const common = Array.from({ length: x.length + 1 }, () => new Int32Array(y.length + 1));
    for (let i = x.length - 1; i >= 0; i--) {
      for (let j = y.length - 1; j >= 0; j--) {
        common[i]![j] = x[i] === y[j] ? common[i + 1]![j + 1]! + 1 : Math.max(common[i + 1]![j]!, common[i]![j + 1]!);
      }
    }
    middle = [];
    let i = 0;
    let j = 0;
    while (i < x.length || j < y.length) {
      if (i < x.length && j < y.length && x[i] === y[j]) {
        middle.push(same(x[i]!));
        i++;
        j++;
      } else if (i < x.length && (j === y.length || common[i + 1]![j]! >= common[i]![j + 1]!)) {
        middle.push(del(x[i++]!));
      } else {
        middle.push(add(y[j++]!));
      }
    }
  }
  return [...a.slice(0, start).map(same), ...middle, ...a.slice(a.length - end).map(same)];
}
