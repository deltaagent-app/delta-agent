import type { ReactNode } from "react";
import { Skeleton as AstryxSkeleton } from "@astryxdesign/core/Skeleton";
import { VStack } from "@astryxdesign/core/VStack";

/** A loading placeholder in the shape of the content it stands for. */
export function Skeleton({
  width = "100%",
  height = 12,
  index,
  className,
}: {
  width?: number | string;
  height?: number | string;
  index?: number;
  className?: string;
}): ReactNode {
  return (
    <span className={`skeleton ${className ?? ""}`} aria-hidden="true">
      <AstryxSkeleton width={width} height={height} radius={1} index={index} />
    </span>
  );
}

/** Placeholder rows for a list that is still loading. */
export function SkeletonRows({
  rows = 5,
  height = 34,
}: {
  rows?: number;
  height?: number;
}): ReactNode {
  return (
    <VStack gap={0} className="skeleton-rows" aria-hidden="true">
      {Array.from({ length: rows }, (_, index) => (
        <div className="skeleton-row" key={index} style={{ height }}>
          <Skeleton width={`${52 + ((index * 13) % 30)}%`} height={10} index={index} />
          <Skeleton width={62} height={9} index={index} />
        </div>
      ))}
    </VStack>
  );
}
