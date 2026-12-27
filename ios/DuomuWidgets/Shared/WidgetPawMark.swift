import SwiftUI

/// Vector Duomu B1 five-piece paw mark for WidgetKit and ActivityKit surfaces.
struct WidgetPawMark: View {
    var mainColor: Color = .white
    var accentColor: Color = Color(red: 227.0 / 255.0, green: 93.0 / 255.0, blue: 66.0 / 255.0)
    var size: CGFloat = 16

    var body: some View {
        Canvas { context, canvasSize in
            let sx = canvasSize.width / 64.0
            let sy = canvasSize.height / 64.0
            let pt: (CGFloat, CGFloat) -> CGPoint = { x, y in CGPoint(x: x * sx, y: y * sy) }

            // The control points use a 64-point grid shared by both targets.

            // Toe 1 (far left)
            var t1 = Path()
            t1.move(to: pt(11.28, 21.24))
            t1.addCurve(to: pt(18.23, 25.38), control1: pt(13.78, 20.23), control2: pt(16.89, 22.08))
            t1.addCurve(to: pt(16.11, 33.19), control1: pt(19.56, 28.69), control2: pt(18.61, 32.18))
            t1.addCurve(to: pt(9.16, 29.05), control1: pt(13.61, 34.21), control2: pt(10.50, 32.35))
            t1.addCurve(to: pt(11.28, 21.24), control1: pt(7.83, 25.75), control2: pt(8.78, 22.25))
            t1.closeSubpath()
            context.fill(t1, with: .color(mainColor))

            // Toe 2 (upper left)
            var t2 = Path()
            t2.move(to: pt(24.40, 10.54))
            t2.addCurve(to: pt(30.39, 16.52), control1: pt(27.19, 10.15), control2: pt(29.87, 12.83))
            t2.addCurve(to: pt(26.28, 23.93), control1: pt(30.91, 20.22), control2: pt(29.07, 23.53))
            t2.addCurve(to: pt(20.30, 17.94), control1: pt(23.50, 24.32), control2: pt(20.82, 21.64))
            t2.addCurve(to: pt(24.40, 10.54), control1: pt(19.78, 14.24), control2: pt(21.62, 10.93))
            t2.closeSubpath()
            context.fill(t2, with: .color(mainColor))

            // Toe 3 (upper right - coral accent #E35D42)
            var t3 = Path()
            t3.move(to: pt(39.60, 10.54))
            t3.addCurve(to: pt(43.70, 17.94), control1: pt(42.38, 10.93), control2: pt(44.22, 14.24))
            t3.addCurve(to: pt(37.72, 23.93), control1: pt(43.18, 21.64), control2: pt(40.50, 24.32))
            t3.addCurve(to: pt(33.61, 16.52), control1: pt(34.93, 23.53), control2: pt(33.09, 20.22))
            t3.addCurve(to: pt(39.60, 10.54), control1: pt(34.13, 12.83), control2: pt(36.81, 10.15))
            t3.closeSubpath()
            context.fill(t3, with: .color(accentColor))

            // Toe 4 (far right)
            var t4 = Path()
            t4.move(to: pt(52.72, 21.24))
            t4.addCurve(to: pt(54.84, 29.05), control1: pt(55.22, 22.25), control2: pt(56.17, 25.75))
            t4.addCurve(to: pt(47.89, 33.19), control1: pt(53.50, 32.35), control2: pt(50.39, 34.21))
            t4.addCurve(to: pt(45.77, 25.38), control1: pt(45.39, 32.18), control2: pt(44.44, 28.69))
            t4.addCurve(to: pt(52.72, 21.24), control1: pt(47.11, 22.08), control2: pt(50.22, 20.23))
            t4.closeSubpath()
            context.fill(t4, with: .color(mainColor))

            // Main pad
            var pad = Path()
            pad.move(to: pt(32.00, 30.75))
            pad.addCurve(to: pt(46.98, 44.27), control1: pt(39.70, 30.75), control2: pt(46.98, 36.99))
            pad.addCurve(to: pt(38.66, 52.38), control1: pt(46.98, 49.26), control2: pt(43.23, 52.38))
            pad.addCurve(to: pt(32.00, 50.93), control1: pt(35.95, 52.38), control2: pt(34.08, 50.93))
            pad.addCurve(to: pt(25.34, 52.38), control1: pt(29.92, 50.93), control2: pt(28.05, 52.38))
            pad.addCurve(to: pt(17.02, 44.27), control1: pt(20.77, 52.38), control2: pt(17.02, 49.26))
            pad.addCurve(to: pt(32.00, 30.75), control1: pt(17.02, 36.99), control2: pt(24.30, 30.75))
            pad.closeSubpath()
            context.fill(pad, with: .color(mainColor))
        }
        .frame(width: size, height: size)
        .accessibilityHidden(true)
    }
}
