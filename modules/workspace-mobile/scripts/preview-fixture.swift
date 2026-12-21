import Foundation
import CoreGraphics
import CoreText

guard CommandLine.arguments.count == 2 else { fatalError("Pass the owned acceptance PDF output path.") }
let output = URL(fileURLWithPath: CommandLine.arguments[1])
var box = CGRect(x: 0, y: 0, width: 420, height: 594)
guard let context = CGContext(output as CFURL, mediaBox: &box, nil) else { fatalError("Could not create the fixture.") }
context.beginPDFPage(nil)
let font = CTFontCreateWithName("Helvetica" as CFString, 22, nil)
let line = CTLineCreateWithAttributedString(NSAttributedString(string: "Loom PDF preview", attributes: [NSAttributedString.Key(kCTFontAttributeName as String): font]))
context.textPosition = CGPoint(x: 40, y: 500)
CTLineDraw(line, context)
context.endPDFPage()
context.closePDF()
