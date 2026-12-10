import { Lock, Ban, Compass, Server } from "lucide-react";
import { LinkButton } from "../components/ui";

const E = {
  401: [Lock, "Sign in to continue", "Your session expired. Request a new code to carry on.", "Sign in", "/login"],
  403: [Ban, "No access to this page", "Your role does not include this area. Ask an administrator.", "Back to dashboard", "/"],
  404: [Compass, "Page not found", "This page moved or never existed.", "Back to dashboard", "/"],
  500: [Server, "Something went wrong", "We hit a problem on our side. Try again in a moment.", "Back to dashboard", "/"],
};
export function ErrorPage({ code = 404 }) {
  const [Icon, title, text, cta, to] = E[code] || E[404];
  return (
    <div className="err-page"><section className="card err-tile">
      <span className="err-ic"><Icon size={26} aria-hidden="true" /></span>
      <div className="muted" style={{ fontWeight: 600 }}>{code}</div>
      <h1 style={{ fontSize: 22 }}>{title}</h1><p className="muted">{text}</p>
      <LinkButton to={to} variant="primary">{cta}</LinkButton>
    </section></div>
  );
}
export default ErrorPage;
