import { Navigate } from "@tanstack/react-router";

/** An address that doesn't exist, or that this person may not open. */
export const NotHere = () => <Navigate to="/" replace />;
