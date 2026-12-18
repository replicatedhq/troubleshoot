package analyzer

import "fmt"

type ComparisonOperator int

const (
	Unknown ComparisonOperator = iota
	Equal
	NotEqual
	GreaterThan
	GreaterThanOrEqual
	LessThan
	LessThanOrEqual
)

func ParseComparisonOperator(s string) (ComparisonOperator, error) {
	switch s {
	case "=", "==", "===":
		return Equal, nil
	case "!=", "!==":
		return NotEqual, nil
	case "<":
		return LessThan, nil
	case ">":
		return GreaterThan, nil
	case "<=":
		return LessThanOrEqual, nil
	case ">=":
		return GreaterThanOrEqual, nil
	}

	return Unknown, fmt.Errorf("unknown operator: %s", s)
}

// matches applies the operator to the ordering of the actual and expected values.
func (op ComparisonOperator) matches(order int) (bool, error) {
	switch op {
	case Equal:
		return order == 0, nil
	case NotEqual:
		return order != 0, nil
	case LessThan:
		return order < 0, nil
	case LessThanOrEqual:
		return order <= 0, nil
	case GreaterThan:
		return order > 0, nil
	case GreaterThanOrEqual:
		return order >= 0, nil
	default:
		return false, fmt.Errorf("unsupported comparison operator %d", op)
	}
}
