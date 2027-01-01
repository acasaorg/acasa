/** The icon of an app from the catalogue, or the first letters of its name. */
export function AppIcon({
  iconSvg,
  name,
  className = "size-12",
}: {
  iconSvg?: string | undefined;
  name: string;
  className?: string;
}) {
  const shape = `grid shrink-0 place-items-center overflow-hidden rounded-[30%] ${className}`;
  if (iconSvg?.trim().startsWith("<svg")) {
    // As a picture, so that nothing in it can run.
    return (
      <span data-app-icon className={`${shape} bg-surface-container-high`}>
        <img
          src={`data:image/svg+xml;utf8,${encodeURIComponent(iconSvg)}`}
          alt=""
          className="size-3/4 object-contain"
        />
      </span>
    );
  }
  return (
    <span
      data-app-icon
      aria-hidden="true"
      className={`${shape} bg-primary font-semibold text-on-primary`}
    >
      {name.trim().slice(0, 2).toUpperCase() || "AP"}
    </span>
  );
}
