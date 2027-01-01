import { Icon } from "./icons";

/** The house of acasa. */
export const BrandMark = ({ className = "size-[30px]" }: { className?: string }) => (
  <Icon name="house" className={`text-primary ${className}`} />
);
