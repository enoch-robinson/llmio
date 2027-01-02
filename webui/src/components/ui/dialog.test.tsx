import { render, screen } from "@testing-library/react"
import { expect, it } from "vitest"
import { AlertDialog, AlertDialogContent, AlertDialogDescription, AlertDialogTitle } from "./alert-dialog"
import { Dialog, DialogContent, DialogDescription, DialogTitle } from "./dialog"

it.each([
  { slot: "dialog", Root: Dialog, Content: DialogContent, Title: DialogTitle, Description: DialogDescription },
  { slot: "alert-dialog", Root: AlertDialog, Content: AlertDialogContent, Title: AlertDialogTitle, Description: AlertDialogDescription },
])("$slot 打开和关闭时只有遮罩淡入淡出，内容保持不透明", ({ slot, Root, Content, Title, Description }) => {
  render(
    <Root open>
      <Content>
        <Title>标题</Title>
        <Description>说明</Description>
      </Content>
    </Root>
  )

  const content = screen.getByRole(slot === "dialog" ? "dialog" : "alertdialog")
  expect(content).toHaveClass("bg-background")
  expect(content.className).not.toMatch(/\bfade-(in|out)\b/)
  expect(document.querySelector(`[data-slot="${slot}-overlay"]`)).toHaveClass(
    "data-[state=open]:fade-in-0", "data-[state=closed]:fade-out-0"
  )
})
