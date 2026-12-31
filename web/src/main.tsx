import "@fontsource-variable/hanken-grotesk";
import { StrictMode } from "react";
import { createRoot } from "react-dom/client";
import { App } from "./App";
import { Gate } from "./SignIn";
import { showScrollbarsWhileScrolling } from "./scrollbars";
import "./style.css";

showScrollbarsWhileScrolling();

createRoot(document.getElementById("root")!).render(
  <StrictMode>
    <Gate><App /></Gate>
  </StrictMode>,
);
