export function ListSkeleton() {
  return (
    <div className="card list-skeleton" aria-busy="true" aria-label="加载中">
      {[0, 1, 2].map((i) => (
        <div key={i} className="skeleton skeleton-row" />
      ))}
    </div>
  );
}
