// Self-contained virtualization math for fixed-height rows and responsive grids.
// Avoids Svelte 5 third-party virtualizer compatibility issues while keeping bundle tiny.

export interface VirtualRange {
  startIndex: number;
  endIndex: number;
  offsetTop: number;
  totalHeight: number;
  columns: number;
}

export function calcListRange(
  totalItems: number,
  itemHeight: number,
  scrollTop: number,
  viewportHeight: number,
  overscan = 6,
): VirtualRange {
  if (totalItems <= 0 || itemHeight <= 0) {
    return { startIndex: 0, endIndex: 0, offsetTop: 0, totalHeight: 0, columns: 1 };
  }
  const totalHeight = totalItems * itemHeight;
  const visibleStart = Math.floor(Math.max(0, scrollTop) / itemHeight);
  const visibleCount = Math.ceil(Math.max(1, viewportHeight) / itemHeight);
  const startIndex = Math.max(0, visibleStart - overscan);
  const endIndex = Math.min(totalItems, visibleStart + visibleCount + overscan);
  return {
    startIndex,
    endIndex,
    offsetTop: startIndex * itemHeight,
    totalHeight,
    columns: 1,
  };
}

export function calcGridRange(
  totalItems: number,
  containerWidth: number,
  minCellWidth: number,
  rowHeight: number,
  gap: number,
  scrollTop: number,
  viewportHeight: number,
  overscanRows = 2,
): VirtualRange {
  if (totalItems <= 0 || rowHeight <= 0) {
    return { startIndex: 0, endIndex: 0, offsetTop: 0, totalHeight: 0, columns: 1 };
  }
  const columns = Math.max(1, Math.floor((Math.max(containerWidth, minCellWidth) + gap) / (minCellWidth + gap)));
  const totalRows = Math.ceil(totalItems / columns);
  const stride = rowHeight + gap;
  const totalHeight = Math.max(0, totalRows * stride - gap);
  const firstVisibleRow = Math.floor(Math.max(0, scrollTop) / stride);
  const visibleRows = Math.ceil(Math.max(1, viewportHeight) / stride);
  const startRow = Math.max(0, firstVisibleRow - overscanRows);
  const endRow = Math.min(totalRows, firstVisibleRow + visibleRows + overscanRows);
  return {
    startIndex: startRow * columns,
    endIndex: Math.min(totalItems, endRow * columns),
    offsetTop: startRow * stride,
    totalHeight,
    columns,
  };
}
